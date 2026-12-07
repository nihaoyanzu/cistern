package downloader

import (
	"bytes"
	"context"
	"fmt"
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

// slowRangeTransport 在 GET 时人为放慢，便于让多个请求重叠到同一 in-flight 下载。
func slowRangeTransport(payload []byte, getDelay time.Duration, gets *atomic.Int32, started chan<- struct{}) integrityRoundTripFunc {
	var once sync.Once
	return func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Content-Length", fmt.Sprint(len(payload)))
		h.Set("ETag", `"stable"`)
		if r.Method == http.MethodHead {
			return &http.Response{
				StatusCode: http.StatusOK, Header: h,
				Body: io.NopCloser(bytes.NewReader(nil)), ContentLength: int64(len(payload)), Request: r,
			}, nil
		}
		if gets != nil {
			gets.Add(1)
		}
		if started != nil {
			once.Do(func() { close(started) })
		}
		if getDelay > 0 {
			time.Sleep(getDelay)
		}
		start, end := rangeForTestRange(r.Header.Get("Range"), int64(len(payload)))
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		return &http.Response{
			StatusCode:    http.StatusPartialContent,
			Header:        h,
			Body:          io.NopCloser(bytes.NewReader(payload[start : end+1])),
			ContentLength: end - start + 1,
			Request:       r,
		}, nil
	}
}

func TestConcurrentSameURLCoalescesUpstream(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 32*1024) // 512 KiB
	engine, manager := newDownloadEngine(t)

	var gets atomic.Int32
	var waiting atomic.Int32
	engine.client.Transport = slowRangeTransport(payload, 80*time.Millisecond, &gets, nil)
	engine.headClient.Transport = engine.client.Transport

	url := "https://mirror.test/coalesce/data.bin"
	key := cache.KeyFromURL(url)
	const callers = 16
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			res, err := engine.GetOrDownload(ctx, Options{
				URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
				HasKnownSize: true, KnownSize: int64(len(payload)),
				ChunkSize: int64(len(payload)), Concurrency: 1,
				OnWaiting: func() { waiting.Add(1) },
			})
			if err != nil {
				errs <- err
				return
			}
			if res.Size != int64(len(payload)) {
				errs <- fmt.Errorf("size = %d", res.Size)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent caller failed: %v", err)
	}
	if n := gets.Load(); n != 1 {
		t.Fatalf("upstream GET count = %d, want 1 (coalesced)", n)
	}
	if waiting.Load() == 0 {
		t.Fatal("expected at least one follower to wait on in-flight download")
	}
	entry, ok := manager.Get(key, "huggingface")
	if !ok || entry.Size != int64(len(payload)) {
		t.Fatalf("cache entry = %+v ok=%v", entry, ok)
	}
}

func TestConcurrentDistinctDownloadsAllSucceed(t *testing.T) {
	engine, manager := newDownloadEngine(t)
	engine.client.Transport = slowRangeTransport([]byte("x"), 0, nil, nil)
	// 每个 URL 返回不同长度，确认没有串写
	engine.client.Transport = integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		payload := bytes.Repeat([]byte(r.URL.Path), 1024)
		h := make(http.Header)
		h.Set("Content-Length", fmt.Sprint(len(payload)))
		h.Set("ETag", `"stable"`)
		if r.Method == http.MethodHead {
			return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(bytes.NewReader(nil)), ContentLength: int64(len(payload)), Request: r}, nil
		}
		start, end := rangeForTestRange(r.Header.Get("Range"), int64(len(payload)))
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		return &http.Response{StatusCode: http.StatusPartialContent, Header: h, Body: io.NopCloser(bytes.NewReader(payload[start : end+1])), ContentLength: end - start + 1, Request: r}, nil
	})
	engine.headClient.Transport = engine.client.Transport

	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			url := fmt.Sprintf("https://mirror.test/distinct/%d", i)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := engine.GetOrDownload(ctx, Options{
				URL: url, SourceURL: url, CacheKey: cache.KeyFromURL(url), Platform: "huggingface", Kind: "package",
				ChunkSize: 4 * 1024, Concurrency: 2,
			}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("distinct download failed: %v", err)
	}
	for i := 0; i < n; i++ {
		url := fmt.Sprintf("https://mirror.test/distinct/%d", i)
		key := cache.KeyFromURL(url)
		if _, ok := manager.Get(key, "huggingface"); !ok {
			t.Fatalf("url %d not cached", i)
		}
	}
}

func TestFollowerCancellationDoesNotAbortLeader(t *testing.T) {
	payload := bytes.Repeat([]byte("z"), 256*1024)
	engine, manager := newDownloadEngine(t)
	started := make(chan struct{})
	engine.client.Transport = slowRangeTransport(payload, 120*time.Millisecond, nil, started)
	engine.headClient.Transport = engine.client.Transport

	url := "https://mirror.test/follower-cancel/data.bin"
	key := cache.KeyFromURL(url)
	opt := Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
		ChunkSize: int64(len(payload)), Concurrency: 1,
	}

	leaderDone := make(chan error, 1)
	go func() {
		_, err := engine.GetOrDownload(context.Background(), opt)
		leaderDone <- err
	}()
	<-started
	// 跟随者加入后立即取消；不应影响 leader。
	fctx, fcancel := context.WithCancel(context.Background())
	followerDone := make(chan error, 1)
	go func() {
		_, err := engine.GetOrDownload(fctx, opt)
		followerDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	fcancel()
	if err := <-followerDone; err == nil {
		t.Fatal("cancelled follower returned success")
	}
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader aborted by follower cancellation: %v", err)
	}
	if _, ok := manager.Get(key, "huggingface"); !ok {
		t.Fatal("leader result not cached")
	}
}

func TestCancelInFlightAbortsDownload(t *testing.T) {
	payload := bytes.Repeat([]byte("q"), 512*1024)
	engine, manager := newDownloadEngine(t)
	started := make(chan struct{})
	engine.client.Transport = slowRangeTransport(payload, 200*time.Millisecond, nil, started)
	engine.headClient.Transport = engine.client.Transport

	url := "https://mirror.test/cancel-inflight/data.bin"
	key := cache.KeyFromURL(url)
	done := make(chan error, 1)
	go func() {
		_, err := engine.GetOrDownload(context.Background(), Options{
			URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
			HasKnownSize: true, KnownSize: int64(len(payload)),
			ChunkSize: 64 * 1024, Concurrency: 1,
		})
		done <- err
	}()
	<-started
	engine.CancelInFlight(key)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("CancelInFlight did not abort the download")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CancelInFlight left download hanging")
	}
	if _, ok := manager.Get(key, "huggingface"); ok {
		t.Fatal("cancelled download was committed")
	}
	// 取消不存在的 key 不应 panic
	engine.CancelInFlight("no-such-key")
	var nilEngine *Engine
	nilEngine.CancelInFlight("no-such-key")
}

func TestInflightClearedAfterError(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	var hits atomic.Int32
	engine.client.Transport = integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits.Add(1)
		h := make(http.Header)
		h.Set("Content-Length", "0")
		return &http.Response{StatusCode: http.StatusNotFound, Header: h, Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
	})
	engine.headClient.Transport = engine.client.Transport
	url := "https://mirror.test/missing/file.bin"
	key := cache.KeyFromURL(url)
	opt := Options{URL: url, SourceURL: url, CacheKey: key, Platform: "pypi", Kind: "package"}
	if _, err := engine.GetOrDownload(context.Background(), opt); err == nil {
		t.Fatal("404 reported success")
	}
	// in-flight 必须清理，后续调用应重新访问上游而不是永久等待
	if _, err := engine.GetOrDownload(context.Background(), opt); err == nil {
		t.Fatal("second 404 reported success")
	}
	if hits.Load() < 2 {
		t.Fatalf("in-flight not cleared after error (upstream hits = %d)", hits.Load())
	}
}

// 交互下载与预取共用任务槽。若 download() 结束后不释放任务槽，
// 连续 MaxConcurrent 次下载后所有后续请求都会永久等待。
func TestTaskSlotReleasedAfterInteractiveDownload(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	lim := ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 1, MaxConnections: 2}, 0.3)
	engine := New(manager, lim, "", nil, nil, nil)
	engine.client.Transport = slowRangeTransport([]byte("slot"), 0, nil, nil)
	engine.headClient.Transport = engine.client.Transport

	for i := 0; i < 5; i++ {
		url := fmt.Sprintf("https://mirror.test/slot/%d.bin", i)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := engine.GetOrDownload(ctx, Options{
			URL: url, SourceURL: url, CacheKey: cache.KeyFromURL(url), Platform: "pypi", Kind: "package",
		})
		cancel()
		if err != nil {
			t.Fatalf("download %d blocked: task slot leaked (%v)", i, err)
		}
	}
}

func BenchmarkGetOrDownloadCacheHit(b *testing.B) {
	engine, _ := newDownloadEngine(b)
	payload := bytes.Repeat([]byte("h"), 64*1024)
	engine.client.Transport = slowRangeTransport(payload, 0, nil, nil)
	engine.headClient.Transport = engine.client.Transport
	url := "https://mirror.test/bench/hit.bin"
	key := cache.KeyFromURL(url)
	opt := Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
		ChunkSize: int64(len(payload)), Concurrency: 1,
	}
	if _, err := engine.GetOrDownload(context.Background(), opt); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := engine.GetOrDownload(context.Background(), opt); err != nil {
			b.Fatal(err)
		}
	}
}
