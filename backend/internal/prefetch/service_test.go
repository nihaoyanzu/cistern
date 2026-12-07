package prefetch

import (
	"context"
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

type prefetchEnv struct {
	svc    *Service
	cfgMgr *config.Manager
	cache  *cache.Manager
	dl     *downloader.Engine
}

func newPrefetchEnv(t *testing.T, mutate func(*config.Config)) *prefetchEnv {
	t.Helper()
	cfgMgr, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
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
	sched := scheduler.New(limiters, func() config.SchedulerConfig { return cfgMgr.Get().Scheduler }, log)
	tr := traffic.New(cfgMgr.Store())
	t.Cleanup(tr.Close)
	dl := downloader.New(cacheMgr, limiters, "", log, func() float64 { return 1 }, tr)
	return &prefetchEnv{
		svc:    New(cfgMgr, cacheMgr, dl, sched, log),
		cfgMgr: cfgMgr,
		cache:  cacheMgr,
		dl:     dl,
	}
}

func TestNormalizePrefetchPlatform(t *testing.T) {
	cases := map[string]string{
		"":            "",
		"HF":          "huggingface",
		" hf ":        "huggingface",
		"go":          "goproxy",
		"PyPI":        "pypi",
		"docker":      "docker",
		"  maven  ":   "maven",
		"HUGGINGFACE": "huggingface",
	}
	for in, want := range cases {
		if got := normalizePrefetchPlatform(in); got != want {
			t.Errorf("normalizePrefetchPlatform(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlatformNameForItem(t *testing.T) {
	if got := platformNameForItem("https://huggingface.co/owner/repo/resolve/main/model.bin"); got != "huggingface" {
		t.Fatalf("hf owner = %q", got)
	}
	if got := platformNameForItem("ftp://example.test/a.bin"); got != "unknown" {
		t.Fatalf("unknown owner = %q", got)
	}
}

func TestResolvePlatform(t *testing.T) {
	env := newPrefetchEnv(t, nil)
	cfg := env.cfgMgr.Get()

	p, pc, name := resolvePlatform(cfg, "https://example.test/a.whl", "pypi")
	if p == nil || name != "pypi" || pc.Download.Concurrency == 0 {
		t.Fatalf("hint resolve = %v %q %+v", p, name, pc)
	}
	// 未知提示回退到 URL 认领
	p, _, name = resolvePlatform(cfg, "https://huggingface.co/o/r/resolve/main/a.bin", "bogus")
	if p == nil || name != "huggingface" {
		t.Fatalf("fallback resolve = %v %q", p, name)
	}
	// 完全无法识别
	p, _, name = resolvePlatform(cfg, "not a url", "")
	if p != nil || name != "unknown" {
		t.Fatalf("unknown resolve = %v %q", p, name)
	}
}

func TestTokenInvalidation(t *testing.T) {
	s := &Service{platformEpoch: map[string]uint64{}, active: map[string]waitingItem{}}
	s.mu.Lock()
	tok := s.tokenLocked("https://example.test/a.whl", "pypi")
	ok := s.tokenCurrentLocked(tok)
	s.mu.Unlock()
	if !ok || tok.platform != "pypi" {
		t.Fatalf("token = %+v ok=%v", tok, ok)
	}

	s.invalidateMatching("pypi")
	s.mu.Lock()
	ok = s.tokenCurrentLocked(tok)
	s.mu.Unlock()
	if ok {
		t.Fatal("token should be stale after per-platform invalidation")
	}

	s.mu.Lock()
	tok = s.tokenLocked("https://example.test/a.whl", "pypi")
	s.mu.Unlock()
	s.invalidateMatching("")
	s.mu.Lock()
	ok = s.tokenCurrentLocked(tok)
	s.mu.Unlock()
	if ok {
		t.Fatal("token should be stale after global invalidation")
	}
}

func TestExpandItem(t *testing.T) {
	env := newPrefetchEnv(t, nil)
	// 未被平台认领的绝对 URL 原样入队
	urls, _, err := env.svc.expandItem(context.Background(), "https://files.example/unknown.bin")
	if err != nil || len(urls) != 1 || urls[0] != "https://files.example/unknown.bin" {
		t.Fatalf("raw url expand = %v %v", urls, err)
	}
	if _, _, err := env.svc.expandItem(context.Background(), "ftp://example.test/a.bin"); err == nil {
		t.Fatal("expected error for unrecognized item")
	}
}

func TestExpandItemDisabledPlatform(t *testing.T) {
	env := newPrefetchEnv(t, func(c *config.Config) {
		pcfg := c.Platforms["pypi"]
		pcfg.Enabled = false
		c.Platforms["pypi"] = pcfg
	})
	_, _, err := env.svc.expandItem(context.Background(), "demo-package==1.0")
	if err == nil || !strings.Contains(err.Error(), "未启用") {
		t.Fatalf("disabled expand = %v", err)
	}
}

func TestStartShutdownAndResume(t *testing.T) {
	env := newPrefetchEnv(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	env.svc.Start(ctx)
	t.Cleanup(cancel)

	if err := env.svc.PrepareShutdown(); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.EnqueuePlatform([]string{"https://files.example/a.bin"}, "pypi"); err == nil {
		t.Fatal("enqueue during shutdown should fail")
	}
	// 空列表也不受欢迎，但返回 shutdown 错误优先
	if err := env.svc.EnqueuePlatform(nil, ""); err == nil {
		t.Fatal("empty enqueue during shutdown should fail")
	}
	env.svc.ResumeAfterFailedRestart()
	if err := env.svc.EnqueuePlatform(nil, ""); err != nil {
		t.Fatalf("empty enqueue after resume = %v", err)
	}
}

func TestCancelMatchingAndPurge(t *testing.T) {
	env := newPrefetchEnv(t, nil)
	if n := env.svc.CancelMatching("pypi"); n != 0 {
		t.Fatalf("cancel matching = %d", n)
	}
	if c, cl := env.svc.Purge(""); c != 0 || cl != 0 {
		t.Fatalf("purge = %d %d", c, cl)
	}
	if c, cl := env.svc.PurgeAll(""); c != 0 || cl != 0 {
		t.Fatalf("purge all = %d %d", c, cl)
	}
	if env.svc.Cancel("missing-task") {
		t.Fatal("cancel missing task returned true")
	}
}

func TestPrefetchBackendWrappers(t *testing.T) {
	body := []byte("<html><a href='/packages/x/y/pkg-1.0.tar.gz'>pkg</a></html>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	env := newPrefetchEnv(t, nil)

	status, hdr, got, err := env.svc.ProxyBytes(context.Background(), http.MethodGet, srv.URL+"/simple/pkg/", nil, nil, "pypi", true)
	if err != nil || status != http.StatusOK || string(got) != string(body) {
		t.Fatalf("ProxyBytes = %d %q %v", status, got, err)
	}
	if hdr.Get("Content-Type") == "" {
		t.Fatal("ProxyBytes lost content type")
	}

	ent, err := env.svc.PutBytes("pypi:index:test", body, "text/html", 60, cache.Meta{SourceURL: srv.URL, Kind: "index"})
	if err != nil {
		t.Fatal(err)
	}
	if read, data, ok := env.cache.ReadAll(ent.Key, "pypi"); !ok || string(data) != string(body) || read.ContentType != "text/html" {
		t.Fatalf("PutBytes roundtrip = %+v %q", read, data)
	}

	idx, ct, err := env.svc.FetchSimpleIndex(context.Background(), srv.URL+"/simple/pkg/", "pypi", 60, true)
	if err != nil || string(idx) != string(body) || ct == "" {
		t.Fatalf("FetchSimpleIndex = %q %q %v", idx, ct, err)
	}
	meta, err := env.svc.FetchMetadata(context.Background(), srv.URL+"/packages/x/y/pkg-1.0.tar.gz.metadata", "pypi", 60, true)
	if err != nil || string(meta) != string(body) {
		t.Fatalf("FetchMetadata = %q %v", meta, err)
	}

	env.svc.RememberDigest("https://files.example/a.whl", strings.Repeat("a", 64))
	if got := downloader.LookupDigest("https://files.example/a.whl"); got != strings.Repeat("a", 64) {
		t.Fatalf("RememberDigest = %q", got)
	}
}

func TestDelayedAndWaitingQueues(t *testing.T) {
	env := newPrefetchEnv(t, nil)
	s := env.svc
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // startOneAttempt 直接放弃，只验证队列流转
	s.root = ctx

	s.mu.Lock()
	tok := s.tokenLocked("https://files.example/a.whl", "pypi")
	s.mu.Unlock()
	s.enqueueDelayed("https://files.example/a.whl", "pypi", 0, tok)
	s.enqueueWaiting("https://files.example/b.whl", "pypi", 1, tok)
	s.mu.Lock()
	if len(s.delayed) != 1 || len(s.waiting) != 1 {
		s.mu.Unlock()
		t.Fatalf("queues delayed=%d waiting=%d", len(s.delayed), len(s.waiting))
	}
	s.mu.Unlock()

	// 重复入队去重
	s.enqueueDelayed("https://files.example/a.whl", "pypi", 0, tok)
	s.enqueueWaiting("https://files.example/b.whl", "pypi", 1, tok)
	s.mu.Lock()
	if len(s.delayed) != 1 || len(s.waiting) != 1 {
		s.mu.Unlock()
		t.Fatalf("dedup failed delayed=%d waiting=%d", len(s.delayed), len(s.waiting))
	}
	s.mu.Unlock()
	// 延迟队列优先：入 delayed 时把同 URL 从 waiting 移除
	s.enqueueDelayed("https://files.example/b.whl", "pypi", 1, tok)
	s.mu.Lock()
	if len(s.waiting) != 0 || len(s.delayed) != 2 {
		s.mu.Unlock()
		t.Fatalf("priority move waiting=%d delayed=%d", len(s.waiting), len(s.delayed))
	}
	// 让 delayed 到期
	for i := range s.delayed {
		s.delayed[i].after = time.Now().Add(-time.Second)
	}
	s.mu.Unlock()

	s.drainDelayed(ctx)
	s.mu.Lock()
	if len(s.delayed) != 0 {
		s.mu.Unlock()
		t.Fatalf("delayed not drained: %v", s.delayed)
	}
	if len(s.transit) != 0 {
		s.mu.Unlock()
		t.Fatalf("transit not finished: %v", s.transit)
	}
	s.mu.Unlock()

	s.enqueueWaiting("https://files.example/c.whl", "pypi", 0, tok)
	s.drainWaiting(ctx)
	s.mu.Lock()
	if len(s.waiting) != 0 || len(s.transit) != 0 {
		s.mu.Unlock()
		t.Fatalf("waiting not drained: waiting=%v transit=%v", s.waiting, s.transit)
	}
	s.mu.Unlock()

	// 超过最大退避次数不再入队
	tooMany := len(delayedBackoff)
	s.enqueueDelayed("https://files.example/d.whl", "pypi", tooMany, tok)
	s.mu.Lock()
	if len(s.delayed) != 0 {
		s.mu.Unlock()
		t.Fatalf("delayed accepted attempt %d", tooMany)
	}
	s.mu.Unlock()
}

func TestClearDeferredMatching(t *testing.T) {
	env := newPrefetchEnv(t, nil)
	s := env.svc
	s.mu.Lock()
	tokP := s.tokenLocked("https://files.example/a.whl", "pypi")
	tokN := s.tokenLocked("https://registry.example/pkg.tgz", "npm")
	s.mu.Unlock()
	s.enqueueDelayed("https://files.example/a.whl", "pypi", 1, tokP)
	s.enqueueDelayed("https://registry.example/pkg.tgz", "npm", 1, tokN)
	s.enqueueWaiting("https://files.example/b.whl", "pypi", 1, tokP)
	s.enqueueWaiting("https://registry.example/pkg2.tgz", "npm", 1, tokN)
	s.mu.Lock()
	s.transit[1] = waitingItem{url: "https://files.example/a.whl", platform: "pypi"}
	s.transit[2] = waitingItem{url: "https://registry.example/pkg.tgz", platform: "npm"}
	s.mu.Unlock()

	s.ClearDeferredMatching("pypi")
	s.mu.Lock()
	if len(s.delayed) != 1 || s.delayed[0].platform != "npm" {
		s.mu.Unlock()
		t.Fatalf("delayed = %+v", s.delayed)
	}
	if len(s.waiting) != 1 || s.waiting[0].platform != "npm" {
		s.mu.Unlock()
		t.Fatalf("waiting = %+v", s.waiting)
	}
	if _, ok := s.transit[1]; ok {
		s.mu.Unlock()
		t.Fatal("pypi transit kept")
	}
	if _, ok := s.transit[2]; !ok {
		s.mu.Unlock()
		t.Fatal("npm transit removed")
	}
	s.mu.Unlock()

	s.ClearDeferredMatching("")
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.delayed) != 0 || len(s.waiting) != 0 || len(s.transit) != 0 {
		t.Fatalf("clear all left: %+v %+v %+v", s.delayed, s.waiting, s.transit)
	}
}

func TestEnqueuePlatformDownloadsDirectURL(t *testing.T) {
	payload := []byte(strings.Repeat("prefetch-payload-", 2048))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"p1"`)
		start, end := 0, len(payload)-1
		if rg := r.Header.Get("Range"); strings.HasPrefix(rg, "bytes=") {
			parts := strings.SplitN(strings.TrimPrefix(rg, "bytes="), "-", 2)
			if s, err := strconv.Atoi(parts[0]); err == nil {
				start = s
			}
			if len(parts) == 2 && parts[1] != "" {
				if e, err := strconv.Atoi(parts[1]); err == nil {
					end = e
				}
			}
			if end >= len(payload) {
				end = len(payload) - 1
			}
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(end)+"/"+strconv.Itoa(len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
			w.WriteHeader(http.StatusPartialContent)
			if r.Method != http.MethodHead {
				_, _ = w.Write(payload[start : end+1])
			}
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}))
	defer srv.Close()

	env := newPrefetchEnv(t, func(c *config.Config) {
		c.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: srv.URL, FileUpstream: srv.URL,
			Download: config.DownloadConfig{Concurrency: 4, ChunkSize: 8 << 10, MinSize: 0},
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.svc.Start(ctx)

	url := srv.URL + "/packages/ab/cd/pkg-1.0.tar.gz"
	if err := env.svc.EnqueuePlatform([]string{url}, "pypi"); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, e := range env.cache.List() {
			if e.SourceURL != url || e.Kind != "package" || e.Size != int64(len(payload)) {
				continue
			}
			_, data, ok := env.cache.ReadAll(e.Key, "pypi")
			if !ok || len(data) != len(payload) {
				t.Fatalf("cached payload = %d bytes ok=%v", len(data), ok)
			}
			if string(data) != string(payload) {
				t.Fatal("cached payload mismatch")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("prefetch did not cache %s; entries=%v", url, env.cache.List())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
