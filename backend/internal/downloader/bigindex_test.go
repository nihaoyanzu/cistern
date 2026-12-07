package downloader

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

// 根索引体积巨大，必须协商 gzip 传输并解压后再交给调用方，同时汇报进度。
func TestFetchBigIndexRequestsGzipAndReportsProgress(t *testing.T) {
	payload := bytes.Repeat([]byte(`<a href="/simple/pkg-a/">pkg-a</a>`+"\n"), 500)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := buf.Bytes()

	var sawAcceptEncoding string
	transport := integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		sawAcceptEncoding = r.Header.Get("Accept-Encoding")
		h := make(http.Header)
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Length", fmt.Sprint(len(compressed)))
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        h,
			Body:          io.NopCloser(bytes.NewReader(compressed)),
			ContentLength: int64(len(compressed)),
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

	var lastDone, lastTotal atomic.Int64
	data, err := engine.FetchBigIndex(context.Background(), "https://mirror.test/simple/", func(done, total int64) {
		lastDone.Store(done)
		lastTotal.Store(total)
	})
	if err != nil {
		t.Fatalf("FetchBigIndex: %v", err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatalf("decompressed payload mismatch: got %d bytes want %d", len(data), len(payload))
	}
	if sawAcceptEncoding != "gzip" {
		t.Fatalf("Accept-Encoding = %q, want gzip", sawAcceptEncoding)
	}
	if lastDone.Load() != int64(len(compressed)) || lastTotal.Load() != int64(len(compressed)) {
		t.Fatalf("progress done=%d total=%d, want %d/%d",
			lastDone.Load(), lastTotal.Load(), len(compressed), len(compressed))
	}
}
