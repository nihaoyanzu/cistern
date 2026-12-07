package downloader

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

// oneSlotEngine 使用 MaxConcurrent=1 的引擎，任何任务槽泄漏都会让后续调用卡死。
func oneSlotEngine(t *testing.T) *Engine {
	t.Helper()
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	limiters := ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 1, MaxConnections: 1}, 0.3)
	return New(manager, limiters, "", nil, nil, nil)
}

func TestGetOrDownloadCacheHitReleasesPrefetchSlot(t *testing.T) {
	engine := oneSlotEngine(t)
	url := "https://mirror.test/cachehit/file.bin"
	key := cache.KeyFromURL(url)
	if _, err := engine.cache.PutBytes(key, []byte("cached"), "application/octet-stream", 600, cache.Meta{
		SourceURL: url,
		Kind:      "package",
	}); err != nil {
		t.Fatal(err)
	}

	var acquired, progress atomic.Int32
	opt := Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "pypi", Kind: "package",
		Prefetch: true, TaskID: "task-1",
		OnAcquired: func() { acquired.Add(1) },
		OnProgress: func(done, total int64) { progress.Add(1) },
	}
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		res, err := engine.GetOrDownload(ctx, opt)
		cancel()
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if !res.FromCache || res.Strategy != "cache" || res.Size != 6 {
			t.Fatalf("result = %+v", res)
		}
	}
	if acquired.Load() != 3 || progress.Load() == 0 {
		t.Fatalf("acquired=%d progress=%d", acquired.Load(), progress.Load())
	}
}

func TestGetOrDownloadCacheHitCallbacks(t *testing.T) {
	engine := oneSlotEngine(t)
	url := "https://mirror.test/cachehit/callbacks.bin"
	key := cache.KeyFromURL(url)
	if _, err := engine.cache.PutBytes(key, []byte("abcd"), "application/octet-stream", 600, cache.Meta{
		SourceURL: url,
		Kind:      "package",
	}); err != nil {
		t.Fatal(err)
	}
	var done, total int64
	var waited atomic.Int32
	res, err := engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "pypi", Kind: "package",
		OnWaiting:  func() { waited.Add(1) },
		OnProgress: func(d, tt int64) { done, total = d, tt },
	})
	if err != nil || !res.FromCache || done != 4 || total != 4 || waited.Load() != 0 {
		t.Fatalf("res=%+v done=%d total=%d waited=%d err=%v", res, done, total, waited.Load(), err)
	}
}

func TestGetOrDownloadDigestMismatchDropsCache(t *testing.T) {
	engine := oneSlotEngine(t)
	url := "https://mirror.test/digest-mismatch/pkg.whl"
	key := cache.KeyFromURL(url)
	if _, err := engine.cache.PutBytes(key, []byte("stale"), "application/octet-stream", 600, cache.Meta{
		SourceURL: url,
		Kind:      "package",
	}); err != nil {
		t.Fatal(err)
	}
	// 上游失败：由于缓存摘要不匹配被删除，不能再命中旧缓存。
	engine.client = &http.Client{Transport: fixedTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(nil)),
			Request:    r,
		}, nil
	})}
	engine.headClient = engine.client
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := engine.GetOrDownload(ctx, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "pypi", Kind: "package",
		ExpectedSHA256: "1111111111111111111111111111111111111111111111111111111111111111",
	}); err == nil {
		t.Fatal("expected download failure after stale cache removal")
	}
	if _, ok := engine.cache.Get(key, "pypi"); ok {
		t.Fatal("mismatched cache entry should be removed")
	}
}

func TestGetOrDownloadFollowerGetsLeaderError(t *testing.T) {
	engine := oneSlotEngine(t)
	started := make(chan struct{})
	var once sync.Once
	engine.client = &http.Client{Transport: fixedTransport(func(r *http.Request) (*http.Response, error) {
		once.Do(func() { close(started) })
		time.Sleep(80 * time.Millisecond)
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(nil)),
			Request:    r,
		}, nil
	})}
	engine.headClient = engine.client

	url := "https://mirror.test/leader-error/file.bin"
	opt := Options{URL: url, SourceURL: url, CacheKey: cache.KeyFromURL(url), Platform: "pypi", Kind: "package"}
	leader := make(chan error, 1)
	go func() {
		_, err := engine.GetOrDownload(context.Background(), opt)
		leader <- err
	}()
	<-started
	var waited atomic.Int32
	follower := make(chan error, 1)
	go func() {
		_, err := engine.GetOrDownload(context.Background(), Options{
			URL: url, SourceURL: url, CacheKey: opt.CacheKey, Platform: "pypi", Kind: "package",
			OnWaiting: func() { waited.Add(1) },
		})
		follower <- err
	}()

	if err := <-leader; err == nil {
		t.Fatal("leader should fail")
	}
	select {
	case err := <-follower:
		if err == nil {
			t.Fatal("follower should receive leader error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("follower hung")
	}
	if waited.Load() == 0 {
		t.Fatal("follower did not observe waiting state")
	}
}

func TestOptionsMetaHelpers(t *testing.T) {
	opt := Options{URL: "https://mirror.test/a.bin"}
	if got := opt.metaSource(); got != opt.URL {
		t.Fatalf("metaSource = %q", got)
	}
	if got := opt.metaKind(); got != "package" {
		t.Fatalf("default metaKind = %q", got)
	}
	opt.Kind = "metadata"
	if got := opt.metaKind(); got != "metadata" {
		t.Fatalf("metaKind = %q", got)
	}
	opt.Kind = "index"
	if got := opt.metaKind(); got != "index" {
		t.Fatalf("metaKind = %q", got)
	}
}

func TestNotifyHelpersNilSafe(t *testing.T) {
	notifyAcquired(Options{})
	notifyHit(Options{})
	notifyProgress(Options{}, 1, 2)
	var calls atomic.Int32
	notifyHit(Options{OnHit: func() { calls.Add(1) }})
	notifyProgress(Options{OnProgress: func(int64, int64) { calls.Add(1) }}, 1, 2)
	if calls.Load() != 2 {
		t.Fatalf("calls = %d", calls.Load())
	}
}
