package api

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/prefetch"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
	"github.com/nihaoyanzu/cistern/internal/scheduler"
	"github.com/nihaoyanzu/cistern/internal/traffic"
)

// newHFFilesServer 组装带真实 prefetch/downloader 的 Server，便于覆盖 HF 目录接口。
func newHFFilesServer(t *testing.T, handler http.HandlerFunc) *Server {
	t.Helper()
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)

	cfgMgr, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfgMgr.Close() })
	if err := cfgMgr.Update(func(c *config.Config) {
		c.Platforms["huggingface"] = config.PlatformConfig{
			Enabled:      true,
			Upstream:     upstream.URL,
			FileUpstream: upstream.URL,
		}
	}); err != nil {
		t.Fatal(err)
	}
	cfg := cfgMgr.Get()
	cacheMgr, err := cache.New(t.TempDir(), 1, cfgMgr.Store())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })
	log := zap.NewNop()
	limiters := ratelimit.NewRegistry(cfg.RateLimit, cfg.Scheduler.Prefetch.IdleQuotaRatio)
	sched := scheduler.New(limiters, func() config.SchedulerConfig { return cfgMgr.Get().Scheduler }, log)
	tr := traffic.New(cfgMgr.Store())
	t.Cleanup(tr.Close)
	dl := downloader.New(cacheMgr, limiters, "", log, func() float64 { return 1 }, tr)
	pf := prefetch.New(cfgMgr, cacheMgr, dl, sched, log)
	return &Server{
		cfg:            cfgMgr,
		cache:          cacheMgr,
		dl:             dl,
		prefetch:       pf,
		limiters:       limiters,
		sched:          sched,
		traffic:        tr,
		log:            log,
		downloadSecret: []byte("test-secret"),
		searchCache:    map[string]searchCacheEntry{},
	}
}

func TestGetHFFilesInvalidRepoAndDisabled(t *testing.T) {
	s := newPackageServer(t)
	rec := httptest.NewRecorder()
	s.getHFFiles(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hf/files?repo=bad", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid repo status = %d", rec.Code)
	}
	if err := s.cfg.Update(func(c *config.Config) {
		p := c.Platforms["huggingface"]
		p.Enabled = false
		c.Platforms["huggingface"] = p
	}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.getHFFiles(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hf/files?repo=org/repo", nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "disabled") {
		t.Fatalf("disabled status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestGetHFFilesTreeAndCursor(t *testing.T) {
	var gotLimit, gotCursor string
	s := newHFFilesServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotLimit = r.URL.Query().Get("limit")
		gotCursor = r.URL.Query().Get("cursor")
		w.Header().Set("Link", `<`+"http://"+r.Host+`/tree?cursor=abc`+`>; rel="next"`)
		_, _ = w.Write([]byte(`[
			{"type":"file","path":"a.bin","size":3},
			{"type":"directory","path":"dir","size":0},
			{"type":"file","path":"","size":0},
			{"type":"file","path":"b.bin","size":5}
		]`))
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hf/files?repo=org/repo&cursor=prev", nil)
	s.getHFFiles(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	files, _ := out["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("files = %v", out["files"])
	}
	first := files[0].(map[string]any)
	if first["path"] != "a.bin" || first["size"].(float64) != 3 || first["url"] == "" {
		t.Fatalf("first = %v", first)
	}
	if out["next_cursor"] != "abc" {
		t.Fatalf("next_cursor = %v", out["next_cursor"])
	}
	if gotLimit != "100" || gotCursor != "prev" {
		t.Fatalf("limit=%q cursor=%q", gotLimit, gotCursor)
	}
}

func TestGetHFFilesRateLimitAndBadPayload(t *testing.T) {
	s := newHFFilesServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	rec := httptest.NewRecorder()
	s.getHFFiles(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hf/files?repo=org/repo", nil))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("rate limit status=%d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
	}

	s2 := newHFFilesServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`not-json`))
	})
	rec = httptest.NewRecorder()
	s2.getHFFiles(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hf/files?repo=org/repo", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("bad payload status = %d", rec.Code)
	}
}

func TestGetHFFilesUpstreamError(t *testing.T) {
	s := newHFFilesServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	rec := httptest.NewRecorder()
	s.getHFFiles(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hf/files?repo=org/repo", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestDownloadLinkAndServe(t *testing.T) {
	s := newHFFilesServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	// 未缓存：404。
	rec := httptest.NewRecorder()
	s.getPackageDownloadLink(rec, httptest.NewRequest(http.MethodGet, "/api/v1/packages/entry/link?key=missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing status = %d", rec.Code)
	}

	ent := putArtifact(t, s, "https://files.example/models/weights.bin", "package", "application/octet-stream", "weight-bytes")

	rec = httptest.NewRecorder()
	s.getPackageDownloadLink(rec, httptest.NewRequest(http.MethodGet, "/api/v1/packages/entry/link?key="+url.QueryEscape(ent.Key), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("link status = %d body=%s", rec.Code, rec.Body.String())
	}
	link := decodeJSON(t, rec)["url"].(string)
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil)
	rec = httptest.NewRecorder()
	s.downloadPackageEntry(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "weight-bytes" {
		t.Fatalf("download status=%d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "weights.bin") {
		t.Fatalf("content-disposition = %q", got)
	}
}

func TestDownloadEntryRejectsBadLinks(t *testing.T) {
	s := newHFFilesServer(t, func(w http.ResponseWriter, r *http.Request) {})
	ent := putArtifact(t, s, "https://files.example/models/x.bin", "package", "application/octet-stream", "x")

	base := url.Values{"key": {ent.Key}}
	now := time.Now()
	cases := []struct {
		name    string
		expires int64
		sig     func(expires int64) string
	}{
		{"expired", now.Add(-time.Second).Unix(), nil},
		{"too far future", now.Add(10 * time.Minute).Unix(), nil},
		{"bad signature", now.Add(time.Minute).Unix(), func(int64) string { return "AAAA" }},
		{"garbage signature", now.Add(time.Minute).Unix(), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{}
			for k, v := range base {
				q[k] = v
			}
			q.Set("expires", strconv.FormatInt(tc.expires, 10))
			sig := s.downloadSignature(ent.Key, tc.expires)
			if tc.sig != nil {
				q.Set("signature", tc.sig(tc.expires))
			} else if tc.name == "garbage signature" {
				q.Set("signature", "!!!not-base64!!!")
			} else {
				q.Set("signature", base64.RawURLEncoding.EncodeToString(sig))
			}
			rec := httptest.NewRecorder()
			s.downloadPackageEntry(rec, httptest.NewRequest(http.MethodGet, "/api/v1/packages/entry/file?"+q.Encode(), nil))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
			}
		})
	}

	// 合法签名但缓存缺失：404。
	expires := now.Add(time.Minute).Unix()
	q := url.Values{
		"key":       {"ghost"},
		"expires":   {strconv.FormatInt(expires, 10)},
		"signature": {base64.RawURLEncoding.EncodeToString(s.downloadSignature("ghost", expires))},
	}
	rec := httptest.NewRecorder()
	s.downloadPackageEntry(rec, httptest.NewRequest(http.MethodGet, "/api/v1/packages/entry/file?"+q.Encode(), nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing file status = %d", rec.Code)
	}
}

func TestDownloadSignatureStable(t *testing.T) {
	s := newPackageServer(t)
	s.downloadSecret = []byte("k")
	a := s.downloadSignature("cache-key", 123)
	b := s.downloadSignature("cache-key", 123)
	c := s.downloadSignature("cache-key", 124)
	if len(a) != sha256.Size {
		t.Fatalf("digest length = %d", len(a))
	}
	if base64.RawURLEncoding.EncodeToString(a) != base64.RawURLEncoding.EncodeToString(b) {
		t.Fatal("signature not deterministic")
	}
	if base64.RawURLEncoding.EncodeToString(a) == base64.RawURLEncoding.EncodeToString(c) {
		t.Fatal("signature must depend on expiry")
	}
}
