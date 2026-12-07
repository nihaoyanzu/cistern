package downloader

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

func TestETagEquivalentIgnoresWeakPrefix(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{`"abc"`, `"abc"`, true},
		{`"abc"`, `W/"abc"`, true},
		{`W/"abc"`, `"abc"`, true},
		{`W/"abc"`, `w/"abc"`, true},
		{`"abc"`, `"abd"`, false},
		{`"abc"`, ``, false},
		{``, `"abc"`, false},
		{`"abc"`, `"abc-def"`, false},
	}
	for _, c := range cases {
		if got := etagEquivalent(c.a, c.b); got != c.want {
			t.Fatalf("etagEquivalent(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// rangeForTest 解析 "bytes=start-end"。
func rangeForTest(t *testing.T, header string, size int64) (int64, int64) {
	t.Helper()
	var start, end int64
	if _, err := fmt.Sscanf(header, "bytes=%d-%d", &start, &end); err != nil {
		t.Fatalf("bad range %q: %v", header, err)
	}
	if end >= size {
		end = size - 1
	}
	return start, end
}

// 复现 hf-mirror 行为：HEAD 返回强 ETag，Range GET 返回弱 ETag（不透明值相同）。
// 修复前会被判成 content_changed，作废旧进度并最终失败。
func TestWeakETagOnRangeGETDoesNotInvalidateDownload(t *testing.T) {
	payload := []byte("hf mirror weak etag payload")
	var chunkGets int
	transport := integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Content-Length", fmt.Sprint(len(payload)))
		if r.Method == http.MethodGet {
			chunkGets++
			start, end := rangeForTest(t, r.Header.Get("Range"), int64(len(payload)))
			h.Set("ETag", `W/"linked-v1"`)
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Header:        h,
				Body:          io.NopCloser(bytes.NewReader(payload[start : end+1])),
				ContentLength: end - start + 1,
				Request:       r,
			}, nil
		}
		h.Set("ETag", `"linked-v1"`)
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        h,
			Body:          io.NopCloser(bytes.NewReader(nil)),
			ContentLength: int64(len(payload)),
			Request:       r,
		}, nil
	})

	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	engine := New(manager, ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 4, MaxConnections: 4}, 0.3), "", nil, nil, nil)
	engine.client.Transport = transport
	engine.headClient.Transport = transport

	url := "https://hf-mirror.test/repo/resolve/main/LICENSE"
	result, err := engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: cache.KeyFromURL(url), Platform: "huggingface", Kind: "package",
		ChunkSize: int64(len(payload)), Concurrency: 1,
	})
	if err != nil {
		t.Fatalf("download failed: %v", err)
	}
	if chunkGets != 1 {
		t.Fatalf("expected a single chunk GET, got %d", chunkGets)
	}
	data, err := os.ReadFile(result.Entry.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatalf("cached bytes mismatch: %q", data)
	}
}
