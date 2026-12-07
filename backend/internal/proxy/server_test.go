package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
	"github.com/nihaoyanzu/cistern/internal/scheduler"
	"github.com/nihaoyanzu/cistern/internal/traffic"
)

type testEnv struct {
	srv    *Server
	cfgMgr *config.Manager
	cache  *cache.Manager
	dl     *downloader.Engine
}

func newProxyTestEnv(t *testing.T, mutate func(*config.Config)) *testEnv {
	t.Helper()
	cfgMgr, err := config.Open(config.Bootstrap{DataDir: t.TempDir(), ProxyAddr: ":0", AdminAddr: ":0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfgMgr.Close() })
	if mutate != nil {
		if err := cfgMgr.Update(mutate); err != nil {
			t.Fatal(err)
		}
	}
	cfg := cfgMgr.Get()
	cacheMgr, err := cache.New(t.TempDir(), 1, cfgMgr.Store())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })
	log := zap.NewNop()
	limiters := ratelimit.NewRegistry(cfg.RateLimit, cfg.Scheduler.Prefetch.IdleQuotaRatio)
	limiters.SetInteractiveTaskReserve(cfg.Scheduler.Prefetch.OnInteractive == "continue")
	sched := scheduler.New(limiters, func() config.SchedulerConfig { return cfgMgr.Get().Scheduler }, log)
	tr := traffic.New(cfgMgr.Store())
	t.Cleanup(tr.Close)
	dl := downloader.New(cacheMgr, limiters, "", log, func() float64 { return 1 }, tr)
	return &testEnv{
		srv:    New(cfgMgr, cacheMgr, dl, sched, limiters, tr, log),
		cfgMgr: cfgMgr,
		cache:  cacheMgr,
		dl:     dl,
	}
}

func (e *testEnv) do(t *testing.T, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.srv.Routes().ServeHTTP(rec, req)
	return rec
}

func TestRoutesHealthAndUnmatched(t *testing.T) {
	env := newProxyTestEnv(t, nil)
	rec := env.do(t, http.MethodGet, "http://mirror.test/health", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.do(t, http.MethodGet, "http://mirror.test/definitely/not/a/package.zzz", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unmatched = %d %s", rec.Code, rec.Body.String())
	}
}

func TestHandleIndexCacheHitAndConditional(t *testing.T) {
	var hits, conditional int
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("ETag", `"idx-1"`)
		if r.Header.Get("If-None-Match") == `"idx-1"` {
			conditional++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, `<html><body><a href="`+upstreamURL+`/packages/ab/cd/pkg-1.0.tar.gz#sha256=`+
			strings.Repeat("a", 64)+`">pkg-1.0.tar.gz</a></body></html>`)
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	env := newProxyTestEnv(t, func(c *config.Config) {
		c.Cache.IndexTTLSeconds = 60
		c.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
		}
	})

	rec := env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("first GET = %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Cache"); got != "MISS" {
		t.Fatalf("first x-cache = %q", got)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing etag")
	}
	// 指向我们自己的地址
	if !strings.Contains(rec.Body.String(), "mirror.test") {
		t.Fatalf("urls not rewritten: %s", rec.Body.String())
	}
	if hits != 1 {
		t.Fatalf("upstream hits = %d", hits)
	}

	// 命中缓存，不再回源
	rec = env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", nil)
	if got := rec.Header().Get("X-Cache"); got != "HIT" {
		t.Fatalf("second x-cache = %q", got)
	}
	if hits != 1 {
		t.Fatalf("cached request hit upstream: %d", hits)
	}

	// HEAD 命中不写正文
	rec = env.do(t, http.MethodHead, "http://mirror.test/simple/pkg/", nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d len=%d", rec.Code, rec.Body.Len())
	}

	// 条件请求命中 304
	rec = env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", map[string]string{"If-None-Match": etag})
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("conditional = %d %s", rec.Code, rec.Body.String())
	}
}

func TestHandleIndexStaleRevalidation(t *testing.T) {
	var mode = "same"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("ETag", `"idx-1"`)
		if r.Method == http.MethodHead {
			if mode == "same" && r.Header.Get("If-None-Match") == `"idx-1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if mode == "same" {
			_, _ = io.WriteString(w, `<a href="/packages/ab/cd/pkg-1.0.tar.gz">pkg-1.0.tar.gz</a>`)
			return
		}
		_, _ = io.WriteString(w, `<a href="/packages/ab/cd/pkg-2.0.tar.gz">pkg-2.0.tar.gz</a>`)
	}))
	defer upstream.Close()

	env := newProxyTestEnv(t, func(c *config.Config) {
		c.Cache.IndexTTLSeconds = 1
		c.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
		}
	})

	rec := env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("prime = %d", rec.Code)
	}
	oldETag := rec.Header().Get("ETag")
	time.Sleep(1100 * time.Millisecond)

	// 条件 HEAD 304 → 续期，沿用旧正文
	rec = env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", nil)
	if got := rec.Header().Get("X-Cache"); got != "REVALIDATED" {
		t.Fatalf("revalidated x-cache = %q body=%s", got, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "pkg-1.0.tar.gz") {
		t.Fatalf("revalidated body = %s", rec.Body.String())
	}
	if rec.Header().Get("ETag") != oldETag {
		t.Fatalf("etag changed: %q vs %q", rec.Header().Get("ETag"), oldETag)
	}

	// 内容变化 → 用新正文写入缓存并按 MISS 响应
	time.Sleep(1100 * time.Millisecond)
	mode = "changed"
	rec = env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "pkg-2.0.tar.gz") {
		t.Fatalf("changed = %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Cache"); got != "MISS" {
		t.Fatalf("changed x-cache = %q", got)
	}
}

func TestHandleIndexStaleFallbackOnUpstreamFailure(t *testing.T) {
	var fail bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<a href="/packages/ab/cd/pkg-1.0.tar.gz">pkg</a>`)
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(c *config.Config) {
		c.Cache.IndexTTLSeconds = 1
		c.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
		}
	})
	if rec := env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", nil); rec.Code != http.StatusOK {
		t.Fatalf("prime = %d", rec.Code)
	}
	time.Sleep(1100 * time.Millisecond)
	fail = true
	rec := env.do(t, http.MethodGet, "http://mirror.test/simple/pkg/", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Cache") != "STALE" {
		t.Fatalf("stale fallback = %d x-cache=%q", rec.Code, rec.Header().Get("X-Cache"))
	}
}

func TestHandlePackageDownloadAndHit(t *testing.T) {
	body := []byte(strings.Repeat("tarball-bytes-", 4096))
	etag := `"abc123"`
	var headCount, getCount int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			headCount++
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("ETag", etag)
			w.Header().Set("Accept-Ranges", "bytes")
			return
		case http.MethodGet:
			getCount++
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("ETag", etag)
			w.Header().Set("Accept-Ranges", "bytes")
			_, _ = w.Write(body)
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	}))
	defer upstream.Close()

	env := newProxyTestEnv(t, func(c *config.Config) {
		c.Platforms["npm"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL, FileUpstream: upstream.URL,
			Download: config.DownloadConfig{Concurrency: 2, ChunkSize: 64 << 10, MinSize: 0},
		}
	})

	rec := env.do(t, http.MethodGet, "http://mirror.test/lodash/-/lodash-4.17.21.tgz", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("download = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != len(body) || rec.Body.String() != string(body) {
		t.Fatalf("body mismatch: %d vs %d", rec.Body.Len(), len(body))
	}
	if got := rec.Header().Get("X-Cache"); got != "MISS" {
		t.Fatalf("download x-cache = %q", got)
	}
	firstGets := getCount

	// 二次请求走缓存
	rec = env.do(t, http.MethodGet, "http://mirror.test/lodash/-/lodash-4.17.21.tgz", nil)
	if rec.Body.String() != string(body) {
		t.Fatalf("cache body mismatch")
	}
	if got := rec.Header().Get("X-Cache"); got != "HIT" {
		t.Fatalf("hit x-cache = %q", got)
	}
	if getCount != firstGets {
		t.Fatalf("cached hit re-downloaded: %d -> %d", firstGets, getCount)
	}
	// HEAD 未缓存的制品：只探测大小，不下载
	rec = env.do(t, http.MethodHead, "http://mirror.test/lodash/-/lodash-4.17.22.tgz", nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d len=%d", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Fatalf("HEAD content-length = %q", got)
	}
	if headCount == 0 {
		t.Fatal("expected HEAD probe")
	}
}

func TestHandleMetadata(t *testing.T) {
	meta := []byte("Metadata-Version: 2.1\nName: pkg\nRequires-Dist: dep\n")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ".metadata") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(meta)))
		w.Header().Set("ETag", `"meta-1"`)
		if r.Method != http.MethodHead {
			_, _ = w.Write(meta)
		}
	}))
	defer upstream.Close()

	env := newProxyTestEnv(t, func(c *config.Config) {
		c.Cache.IndexTTLSeconds = 60
		c.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
			MetadataUpstream: upstream.URL,
			Download:         config.DownloadConfig{Concurrency: 2, ChunkSize: 16 << 10, MinSize: 0},
		}
	})
	target := "http://mirror.test/packages/ab/cd/pkg-1.0-py3-none-any.whl.metadata"
	rec := env.do(t, http.MethodGet, target, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != string(meta) {
		t.Fatalf("metadata = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Cache"); got != "MISS" {
		t.Fatalf("metadata x-cache = %q", got)
	}

	rec = env.do(t, http.MethodGet, target, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != string(meta) {
		t.Fatalf("metadata hit = %d %q", rec.Code, rec.Body.String())
	}

	rec = env.do(t, http.MethodHead, target, nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("metadata HEAD = %d len=%d", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(meta)) {
		t.Fatalf("metadata HEAD length = %q", got)
	}
	if got := rec.Header().Get("ETag"); got == "" {
		t.Fatal("metadata HEAD lost etag")
	}

	// 未缓存的 HEAD：透传上游
	other := "http://mirror.test/packages/ab/cd/pkg-2.0-py3-none-any.whl.metadata"
	rec = env.do(t, http.MethodHead, other, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Cache") != "MISS" {
		t.Fatalf("metadata passthrough HEAD = %d %q", rec.Code, rec.Header().Get("X-Cache"))
	}
}
