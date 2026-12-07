package downloader

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func cacheKeyFor(url string) string {
	return "test:" + url
}

func headResponse(req *http.Request, status int, hdr http.Header, size int64) *http.Response {
	if hdr == nil {
		hdr = http.Header{}
	}
	return &http.Response{
		StatusCode:    status,
		Header:        hdr,
		Body:          io.NopCloser(strings.NewReader("")),
		Request:       req,
		ContentLength: size,
	}
}

func newHeadEngine(fn headProbeTransport) *Engine {
	return &Engine{headClient: &http.Client{Transport: fn}}
}

func TestHeadUpstreamErrorStatuses(t *testing.T) {
	cases := []struct {
		status  int
		code    string
		class   Class
		challen bool
	}{
		{http.StatusNotFound, CodeNotFound, ClassHard, false},
		{http.StatusGone, CodeNotFound, ClassHard, false},
		{http.StatusUnauthorized, CodeAuthRequired, ClassAuthPermanent, true},
		{http.StatusForbidden, CodeForbidden, ClassAuthPermanent, true},
		{http.StatusTooManyRequests, CodeRateLimited, ClassRateLimit, false},
		{http.StatusServiceUnavailable, CodeRateLimited, ClassRateLimit, false},
		{http.StatusInternalServerError, CodeTransientExhausted, ClassTransient, false},
		{http.StatusBadRequest, CodeBadContent, ClassHard, false},
	}
	for _, c := range cases {
		engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
			hdr := http.Header{}
			hdr.Set("Content-Type", "text/plain")
			if c.status == http.StatusUnauthorized || c.status == http.StatusForbidden {
				hdr.Set("WWW-Authenticate", `Bearer realm="x"`)
			}
			return headResponse(req, c.status, hdr, -1), nil
		})
		_, _, _, err := engine.Head(context.Background(), "https://example.test/a.bin", nil)
		if err == nil {
			t.Fatalf("status %d: expected error", c.status)
		}
		if got := ErrorCode(err); got != c.code {
			t.Errorf("status %d code = %q, want %q", c.status, got, c.code)
		}
		if got := ClassOf(err); got != c.class {
			t.Errorf("status %d class = %v, want %v", c.status, got, c.class)
		}
		if c.challen && AuthChallengeOf(err) == nil {
			t.Errorf("status %d lost WWW-Authenticate", c.status)
		}
		if !c.challen && AuthChallengeOf(err) != nil {
			t.Errorf("status %d unexpected challenge", c.status)
		}
	}
}

func TestHeadTransportError(t *testing.T) {
	engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})
	_, _, _, err := engine.Head(context.Background(), "https://example.test/a.bin", nil)
	if err == nil || ClassOf(err) != ClassTransient {
		t.Fatalf("transport error = %v class=%v", err, ClassOf(err))
	}
}

func TestHeadContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
		return nil, req.Context().Err()
	})
	_, _, _, err := engine.Head(ctx, "https://example.test/a.bin", nil)
	if err == nil || ClassOf(err) != ClassCancel {
		t.Fatalf("cancel = %v class=%v", err, ClassOf(err))
	}
}

func TestHeadMissingContentLengthFallsBackToRange(t *testing.T) {
	engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			hdr := http.Header{}
			hdr.Set("Content-Type", "application/octet-stream")
			hdr.Set("ETag", `"head-etag"`)
			// ContentLength = -1 表示上游未给长度
			return headResponse(req, http.StatusOK, hdr, -1), nil
		}
		hdr := http.Header{}
		hdr.Set("Content-Range", "bytes 0-0/987654")
		hdr.Set("Content-Type", "binary/octet-stream")
		hdr.Set("ETag", `"range-etag"`)
		return headResponse(req, http.StatusPartialContent, hdr, 1), nil
	})
	size, ct, _, etag, err := engine.headWithETag(context.Background(), Options{URL: "https://example.test/a.bin"})
	if err != nil {
		t.Fatal(err)
	}
	if size != 987654 {
		t.Fatalf("size = %d", size)
	}
	if ct != "binary/octet-stream" || etag != `"range-etag"` {
		t.Fatalf("header fallback ct=%q etag=%q", ct, etag)
	}
}

func TestHeadRangeIgnoresRange200(t *testing.T) {
	// 上游忽略 Range 直接回整包：CL 即总长
	engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			return headResponse(req, http.StatusOK, nil, 0), nil
		}
		return headResponse(req, http.StatusOK, nil, 4096), nil
	})
	size, _, _, _, err := engine.headWithETag(context.Background(), Options{URL: "https://example.test/a.bin"})
	if err != nil || size != 4096 {
		t.Fatalf("ignored range = %d %v", size, err)
	}
}

func TestHeadRangeUnresolvableSize(t *testing.T) {
	engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			return headResponse(req, http.StatusOK, nil, -1), nil
		}
		// 206 但没有可解析的 Content-Range
		return headResponse(req, http.StatusPartialContent, nil, 0), nil
	})
	_, _, _, err := engine.Head(context.Background(), "https://example.test/a.bin", nil)
	if err == nil || !strings.Contains(err.Error(), "missing content length") {
		t.Fatalf("unresolvable = %v", err)
	}
}

func TestHeadRangeUnexpectedStatus(t *testing.T) {
	engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			return headResponse(req, http.StatusOK, nil, -1), nil
		}
		return headResponse(req, http.StatusNoContent, nil, 0), nil
	})
	_, _, _, err := engine.Head(context.Background(), "https://example.test/a.bin", nil)
	if err == nil || !strings.Contains(err.Error(), "unexpected status") {
		t.Fatalf("unexpected status = %v", err)
	}
}

func TestHeadRangeFailurePropagatesFailError(t *testing.T) {
	// HEAD 无长度 → Range 404：应返回带状态码的 FailError，而不是笼统的 missing CL
	engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			return headResponse(req, http.StatusOK, nil, -1), nil
		}
		return headResponse(req, http.StatusNotFound, nil, -1), nil
	})
	_, _, _, err := engine.Head(context.Background(), "https://example.test/a.bin", nil)
	var fe *FailError
	if !errors.As(err, &fe) || fe.Status != http.StatusNotFound {
		t.Fatalf("range 404 = %v", err)
	}
}

func TestHeadIgnoresZeroContentLengthWithoutRange(t *testing.T) {
	// CL=0 且 Range 也拿不到长度 → 明确报错，不把 0 当成功
	engine := newHeadEngine(func(req *http.Request) (*http.Response, error) {
		return headResponse(req, http.StatusOK, nil, 0), nil
	})
	_, _, _, err := engine.Head(context.Background(), "https://example.test/a.bin", nil)
	if err == nil || !strings.Contains(err.Error(), "content size of zero") {
		t.Fatalf("zero size = %v", err)
	}
}

// 客户端断开（写响应返回 EPIPE 类错误）时必须立刻停止，不能把上游整份文件续传完。
func TestStreamStopsWhenClientDisconnects(t *testing.T) {
	payload := make([]byte, 8<<20)
	for i := range payload {
		payload[i] = byte(i)
	}
	up := &rangeUpstream{payload: payload, etag: `"v1"`}
	engine, manager := newDownloadEngine(t)
	engine.client.Transport = up
	engine.headClient.Transport = up

	url := "https://mirror.test/models/dead-client.bin"
	key := cacheKeyFor(url)
	rec := httptest.NewRecorder()
	writer := &brokenPipeWriter{ResponseRecorder: rec}
	_, err := engine.ServePackage(t.Context(), writer, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
	})
	if err == nil {
		t.Fatal("dead client reported success")
	}
	if ClassOf(err) != ClassCancel {
		t.Fatalf("class = %v, err=%v", ClassOf(err), err)
	}
	// 只允许拉取少量数据（一次连接 + 缓冲），不能把 8MiB 全下完
	if served := up.servedBytes(); served >= int64(len(payload)) {
		t.Fatalf("proxy kept downloading for dead client: %d bytes", served)
	}
	if _, ok := manager.Get(key, "huggingface"); ok {
		t.Fatal("aborted stream committed to cache")
	}
}

// brokenPipeWriter 第一次写就模拟连接断开。
type brokenPipeWriter struct {
	*httptest.ResponseRecorder
	failed bool
}

func (w *brokenPipeWriter) Write(p []byte) (int, error) {
	if !w.failed {
		w.failed = true
		return 0, errors.New("write tcp: broken pipe")
	}
	return w.ResponseRecorder.Write(p)
}
