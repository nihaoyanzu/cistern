package downloader

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func newProxyFetchEngine(t *testing.T) *Engine {
	t.Helper()
	engine, _ := newDownloadEngine(t)
	return engine
}

func useServer(t *testing.T, engine *Engine, srv *httptest.Server) {
	t.Helper()
	engine.client = srv.Client()
	engine.headClient = srv.Client()
	t.Cleanup(srv.Close)
}

func TestProxyHEAD(t *testing.T) {
	engine := newProxyFetchEngine(t)
	var method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		w.WriteHeader(http.StatusNotModified)
	}))
	useServer(t, engine, srv)

	status, err := engine.ProxyHEAD(context.Background(), srv.URL, http.Header{"If-None-Match": {`"x"`}})
	if err != nil || status != http.StatusNotModified || method != http.MethodHead {
		t.Fatalf("status=%d method=%q err=%v", status, method, err)
	}

	status, err = engine.ProxyHEAD(context.Background(), "://bad", nil)
	if err == nil || status != 0 {
		t.Fatalf("bad url status=%d err=%v", status, err)
	}
}

func TestProxyBytesWithBodyDoesNotRetry(t *testing.T) {
	engine := newProxyFetchEngine(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(append([]byte("echo:"), body...))
	}))
	useServer(t, engine, srv)

	status, hdr, data, err := engine.ProxyBytes(context.Background(), http.MethodPost, srv.URL, http.Header{"X-A": {"1"}}, bytes.NewBufferString("hi"), "", false)
	if err != nil || status != 200 || string(data) != "echo:hi" {
		t.Fatalf("status=%d data=%q err=%v", status, data, err)
	}
	if hdr == nil || calls.Load() != 1 {
		t.Fatalf("hdr=%v calls=%d", hdr, calls.Load())
	}

	if _, _, _, err := engine.ProxyBytes(context.Background(), http.MethodPost, "://bad", nil, bytes.NewBufferString("x"), "", false); err == nil {
		t.Fatal("expected build error")
	}
}

func TestProxyBytesPlainGET(t *testing.T) {
	engine := newProxyFetchEngine(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"abc"`)
		_, _ = w.Write([]byte("payload"))
	}))
	useServer(t, engine, srv)

	status, hdr, data, err := engine.ProxyBytes(context.Background(), http.MethodGet, srv.URL, nil, nil, "", false)
	if err != nil || status != 200 || string(data) != "payload" || hdr.Get("ETag") != `"abc"` {
		t.Fatalf("status=%d data=%q hdr=%v err=%v", status, data, hdr, err)
	}

	if _, _, _, err := engine.ProxyBytes(context.Background(), http.MethodGet, "://bad", nil, nil, "", false); err == nil {
		t.Fatal("expected build error")
	}
}

// 限速平台会经过 limitReader：确认按平台读取仍然拿到完整字节，且不重复统计。
func TestProxyBytesWithPlatformLimiter(t *testing.T) {
	engine := newProxyFetchEngine(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("z"), 4096))
	}))
	useServer(t, engine, srv)

	status, _, data, err := engine.ProxyBytes(context.Background(), http.MethodGet, srv.URL, nil, nil, "pypi", false)
	if err != nil || status != 200 || len(data) != 4096 {
		t.Fatalf("status=%d len=%d err=%v", status, len(data), err)
	}
}

type errorBodyTransport struct {
	calls atomic.Int32
	err   error
}

func (t *errorBodyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(errReader{err: t.err}),
		Request:    r,
	}, nil
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// 预取暂停触发的 body 错误应当重连重试，最终把最后一次错误返回。
func TestProxyBytesRetriesPrefetchReconnect(t *testing.T) {
	engine := newProxyFetchEngine(t)
	tr := &errorBodyTransport{err: errPrefetchReconnect}
	engine.client = &http.Client{Transport: tr}

	_, _, _, err := engine.ProxyBytes(context.Background(), http.MethodGet, "https://mirror.test/index", nil, nil, "", false)
	if !errors.Is(err, errPrefetchReconnect) {
		t.Fatalf("err = %v", err)
	}
	if tr.calls.Load() != 3 {
		t.Fatalf("attempts = %d", tr.calls.Load())
	}
}

func TestProxyBytesNonRetryableBodyError(t *testing.T) {
	engine := newProxyFetchEngine(t)
	boom := errors.New("boom")
	tr := &errorBodyTransport{err: boom}
	engine.client = &http.Client{Transport: tr}

	_, _, _, err := engine.ProxyBytes(context.Background(), http.MethodGet, "https://mirror.test/index", nil, nil, "", false)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if tr.calls.Load() != 1 {
		t.Fatalf("attempts = %d", tr.calls.Load())
	}
}

func TestProxyBytesRetryHonorsContextCancel(t *testing.T) {
	engine := newProxyFetchEngine(t)
	tr := &errorBodyTransport{err: errPrefetchReconnect}
	engine.client = &http.Client{Transport: tr}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, _, _, err := engine.ProxyBytes(ctx, http.MethodGet, "https://mirror.test/index", nil, nil, "", false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchSimpleIndexCachesAndFallsBack(t *testing.T) {
	engine := newProxyFetchEngine(t)
	var status atomic.Int32
	status.Store(200)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if status.Load() != 200 {
			w.WriteHeader(int(status.Load()))
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>index</html>"))
	}))
	useServer(t, engine, srv)

	body, ct, err := engine.FetchSimpleIndex(context.Background(), srv.URL, "pypi", 600, false)
	if err != nil || string(body) != "<html>index</html>" || ct == "" {
		t.Fatalf("body=%q ct=%q err=%v", body, ct, err)
	}
	// 第二次应命中缓存，不再请求上游。
	body, _, err = engine.FetchSimpleIndex(context.Background(), srv.URL, "pypi", 600, false)
	if err != nil || string(body) != "<html>index</html>" || hits.Load() != 1 {
		t.Fatalf("cache hit failed body=%q hits=%d err=%v", body, hits.Load(), err)
	}

	// TTL 过期 + 上游 500：回退过期缓存。
	time.Sleep(1100 * time.Millisecond)
	status.Store(500)
	body, _, err = engine.FetchSimpleIndex(context.Background(), srv.URL, "pypi", 1, false)
	if err != nil || string(body) != "<html>index</html>" {
		t.Fatalf("stale fallback body=%q err=%v", body, err)
	}

	// 上游 500 且无缓存：返回状态错误。
	other := srv.URL + "/missing"
	status.Store(503)
	if _, _, err := engine.FetchSimpleIndex(context.Background(), other, "pypi", 0, false); err == nil {
		t.Fatal("expected status error without stale cache")
	}
	// ttl=0 不读缓存：即使同一 URL 已缓存也会重新请求。
	status.Store(200)
	if _, _, err := engine.FetchSimpleIndex(context.Background(), srv.URL, "pypi", 0, false); err != nil {
		t.Fatal(err)
	}
}

func TestFetchSimpleIndexConnectionError(t *testing.T) {
	engine := newProxyFetchEngine(t)
	if _, _, err := engine.FetchSimpleIndex(context.Background(), "http://127.0.0.1:1/x", "pypi", 0, false); err == nil {
		t.Fatal("expected connection error")
	}
}

func TestFetchSimpleIndexGunzipsUpstream(t *testing.T) {
	engine := newProxyFetchEngine(t)
	payload := gzipBytes(t, []byte("<html>gz</html>"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(payload)
	}))
	useServer(t, engine, srv)
	body, _, err := engine.FetchSimpleIndex(context.Background(), srv.URL, "pypi", 0, false)
	if err != nil || string(body) != "<html>gz</html>" {
		t.Fatalf("body=%q err=%v", body, err)
	}
}

func TestFetchMetadataCachesAndFallsBack(t *testing.T) {
	engine := newProxyFetchEngine(t)
	var status atomic.Int32
	status.Store(200)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if status.Load() != 200 {
			w.WriteHeader(int(status.Load()))
			return
		}
		w.Header().Set("Content-Type", "")
		_, _ = w.Write([]byte("Metadata-Version: 2.1\n"))
	}))
	useServer(t, engine, srv)

	body, err := engine.FetchMetadata(context.Background(), srv.URL, "pypi", 600, false)
	if err != nil || string(body) != "Metadata-Version: 2.1\n" {
		t.Fatalf("body=%q err=%v", body, err)
	}
	if _, err := engine.FetchMetadata(context.Background(), srv.URL, "pypi", 600, false); err != nil || hits.Load() != 1 {
		t.Fatalf("cache hit hits=%d err=%v", hits.Load(), err)
	}

	time.Sleep(1100 * time.Millisecond)
	status.Store(500)
	body, err = engine.FetchMetadata(context.Background(), srv.URL, "pypi", 1, false)
	if err != nil || string(body) != "Metadata-Version: 2.1\n" {
		t.Fatalf("stale fallback body=%q err=%v", body, err)
	}

	status.Store(404)
	if _, err := engine.FetchMetadata(context.Background(), srv.URL+"/nope", "pypi", 0, false); err == nil {
		t.Fatal("expected status error")
	}
	if _, err := engine.FetchMetadata(context.Background(), "http://127.0.0.1:1/nope", "pypi", 0, false); err == nil {
		t.Fatal("expected connection error")
	}
}

func TestFetchMetadataDefaultContentType(t *testing.T) {
	engine := newProxyFetchEngine(t)
	const u = "https://mirror.test/meta.whl.metadata"
	engine.client = &http.Client{Transport: fixedTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header), // 上游未声明 Content-Type
			Body:       io.NopCloser(bytes.NewReader([]byte("plain"))),
			Request:    r,
		}, nil
	})}
	if _, err := engine.FetchMetadata(context.Background(), u, "pypi", 600, false); err != nil {
		t.Fatal(err)
	}
	ent, _, ok := engine.cache.ReadAll(cache.KeyFromURL(u), "pypi")
	if !ok {
		t.Fatal("metadata not cached")
	}
	if ent.ContentType != "text/html; charset=utf-8" {
		t.Fatalf("ct = %q", ent.ContentType)
	}
}

type fixedTransport func(*http.Request) (*http.Response, error)

func (f fixedTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func gzipBytes(t *testing.T, in []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(in); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
