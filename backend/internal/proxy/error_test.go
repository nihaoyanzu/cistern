package proxy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
)

// 上游错误码必须原样映射给客户端，否则 pip/npm 的失败重试语义会失真。
func TestPackageUpstreamStatusMapping(t *testing.T) {
	cases := []struct {
		status int
		want   int
		ct     string
	}{
		{http.StatusNotFound, http.StatusNotFound, "text/plain"},
		{http.StatusForbidden, http.StatusForbidden, "text/plain"},
		{http.StatusUnauthorized, http.StatusUnauthorized, "text/plain"},
		{http.StatusInternalServerError, http.StatusBadGateway, "text/plain"},
	}
	for _, c := range cases {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", `Bearer realm="x"`)
			}
			w.Header().Set("Content-Type", c.ct)
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte("upstream says no"))
		}))
		env := newProxyTestEnv(t, func(cfg *config.Config) {
			cfg.Platforms["npm"] = config.PlatformConfig{
				Enabled: true, Upstream: upstream.URL, FileUpstream: upstream.URL,
				Download: config.DownloadConfig{Concurrency: 1, ChunkSize: 4096, MinSize: 0},
			}
		})
		rec := env.do(t, http.MethodGet, "http://mirror.test/lodash/-/lodash-4.17.21.tgz", nil)
		upstream.Close()
		if rec.Code != c.want {
			t.Errorf("upstream %d → %d (%s), want %d", c.status, rec.Code, rec.Body.String(), c.want)
		}
	}
}

// 上游把目录页当制品返回（HTML）时必须拒绝，避免把网页写进缓存。
func TestPackageRejectsHTMLArtifact(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><body>index</body></html>"))
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(cfg *config.Config) {
		cfg.Platforms["npm"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL, FileUpstream: upstream.URL,
			Download: config.DownloadConfig{Concurrency: 1, ChunkSize: 4096, MinSize: 0},
		}
	})
	rec := env.do(t, http.MethodGet, "http://mirror.test/lodash/-/lodash-4.17.21.tgz", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("html artifact = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(strings.ToLower(rec.Body.String()), "html") {
		t.Fatalf("html artifact body = %s", rec.Body.String())
	}
	// HEAD 同样拒绝
	rec = env.do(t, http.MethodHead, "http://mirror.test/lodash/-/lodash-4.17.21.tgz", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("html artifact HEAD = %d", rec.Code)
	}
}

// 401 → 换票重试成功：客户端不应看到 401。
func TestPackageAuthRetryAfterUnauthorized(t *testing.T) {
	var attempts atomic.Int32
	payload := []byte(strings.Repeat("ok-", 2048))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="x"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", "6144")
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(cfg *config.Config) {
		cfg.Platforms["npm"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL, FileUpstream: upstream.URL,
			Download: config.DownloadConfig{Concurrency: 2, ChunkSize: 4096, MinSize: 0},
		}
	})
	rec := env.do(t, http.MethodGet, "http://mirror.test/lodash/-/lodash-4.17.21.tgz", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth retry = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != string(payload) {
		t.Fatalf("auth retry body = %q", rec.Body.String())
	}
	if attempts.Load() < 2 {
		t.Fatalf("no retry observed (attempts=%d)", attempts.Load())
	}
}

// 索引上游 500 且无缓存：不能伪装成 200。
func TestIndexUpstreamErrorWithoutCache(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(cfg *config.Config) {
		cfg.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
		}
	})
	rec := env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("index 500 passthrough = %d %s", rec.Code, rec.Body.String())
	}
}

// 索引上游返回非索引内容（HTML 404 页）时仍按上游状态回传，不能缓存。
func TestIndexNotFoundNotCached(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<html>not found</html>"))
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(cfg *config.Config) {
		cfg.Cache.IndexTTLSeconds = 60
		cfg.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
		}
	})
	for i := 0; i < 2; i++ {
		rec := env.do(t, http.MethodGet, "http://mirror.test/simple/missing/", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("attempt %d status = %d", i, rec.Code)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("404 was cached (upstream hits=%d)", hits.Load())
	}
}

// 元数据上游失败且无缓存 → 502；有缓存 → STALE。
func TestMetadataUpstreamFailure(t *testing.T) {
	var fail atomic.Bool
	meta := []byte("Metadata-Version: 2.1\nName: pkg\n")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(meta)))
		_, _ = w.Write(meta)
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(cfg *config.Config) {
		cfg.Cache.IndexTTLSeconds = 1
		cfg.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
			MetadataUpstream: upstream.URL,
			Download:         config.DownloadConfig{Concurrency: 1, ChunkSize: 4096, MinSize: 0},
		}
	})
	target := "http://mirror.test/packages/ab/cd/pkg-1.0-py3-none-any.whl.metadata"
	if rec := env.do(t, http.MethodGet, target, nil); rec.Code != http.StatusOK {
		t.Fatalf("prime = %d", rec.Code)
	}
	time.Sleep(1100 * time.Millisecond)
	fail.Store(true)
	rec := env.do(t, http.MethodGet, target, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Cache") != "STALE" {
		t.Fatalf("metadata stale = %d x-cache=%q body=%q", rec.Code, rec.Header().Get("X-Cache"), rec.Body.String())
	}
}

// 元数据上游硬失败且无缓存：必须回错误状态，不能是空 200。
func TestMetadataUpstreamNotFoundWithoutCache(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(cfg *config.Config) {
		cfg.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
			MetadataUpstream: upstream.URL,
			Download:         config.DownloadConfig{Concurrency: 1, ChunkSize: 4096, MinSize: 0},
		}
	})
	rec := env.do(t, http.MethodGet, "http://mirror.test/packages/ab/cd/pkg-1.0-py3-none-any.whl.metadata", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("metadata 404 = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() == 0 {
		t.Fatal("metadata 404 returned empty body")
	}
}

// 索引/元数据之外的 HEAD 上游 404 也应原样传递。
func TestPackageHeadUpstreamNotFound(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(cfg *config.Config) {
		cfg.Platforms["npm"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL, FileUpstream: upstream.URL,
			Download: config.DownloadConfig{Concurrency: 1, ChunkSize: 4096, MinSize: 0},
		}
	})
	rec := env.do(t, http.MethodHead, "http://mirror.test/lodash/-/lodash-4.17.21.tgz", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("HEAD 404 = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestUpstreamErrorStatus(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, http.StatusBadGateway},
		{"unknown", errors.New("weird"), http.StatusBadGateway},
		{"auth-required", &downloader.FailError{Code: downloader.CodeAuthRequired, Status: 401}, http.StatusUnauthorized},
		{"forbidden-status", &downloader.FailError{Code: downloader.CodeAuthFailed, Status: 403}, http.StatusForbidden},
		{"not-found", &downloader.FailError{Code: downloader.CodeNotFound, Status: 404}, http.StatusNotFound},
		{"not-found-no-status", &downloader.FailError{Code: downloader.CodeNotFound}, http.StatusNotFound},
		{"transient-500", &downloader.FailError{Code: downloader.CodeTransientExhausted, Status: 500}, http.StatusBadGateway},
		{"text-403", errors.New("chunk status 403"), http.StatusForbidden},
		{"text-401", errors.New("chunk status 401"), http.StatusUnauthorized},
	}
	for _, c := range cases {
		if got := upstreamErrorStatus(c.err); got != c.want {
			t.Errorf("%s: upstreamErrorStatus = %d, want %d", c.name, got, c.want)
		}
	}
}
