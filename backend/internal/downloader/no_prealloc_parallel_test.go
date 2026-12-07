package downloader

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

// rangeServer 提供支持 Range 的静态文件（用于验证不预分配后并发乱序写入仍然完整）。
func rangeServer(t *testing.T, payload []byte) *httptest.Server {
	t.Helper()
	etag := `"` + fmt.Sprintf("etag-%d", len(payload)) + `"`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("ETag", etag)
		h.Set("Content-Length", strconv.Itoa(len(payload)))
		h.Set("Content-Type", "application/octet-stream")
		if r.Method == http.MethodHead {
			return
		}
		rng := r.Header.Get("Range")
		if rng == "" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
			return
		}
		var start, end int64
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &start, &end); err != nil {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		if end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		h.Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	t.Cleanup(srv.Close)
	return srv
}

// 移除预分配后，并发乱序 WriteAt 必须仍然写出完整内容（不能依赖 ftruncate 撑开文件）。
func TestParallelDownloadWithoutPreallocationIsByteExact(t *testing.T) {
	payload := make([]byte, 0, 8<<20)
	for i := 0; i < cap(payload); i++ {
		payload = append(payload, byte(i*7+3))
	}
	srv := rangeServer(t, payload)

	engine, manager := newDownloadEngine(t)
	url := srv.URL + "/big.bin"
	key := cache.KeyFromURL(url)
	res, err := engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		ChunkSize: 512 * 1024, Concurrency: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Size != int64(len(payload)) {
		t.Fatalf("size = %d, want %d", res.Size, len(payload))
	}
	entry, ok := manager.Get(key, "huggingface")
	if !ok {
		t.Fatal("entry not committed")
	}
	got, err := os.ReadFile(entry.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("content mismatch: got %d bytes, want %d", len(got), len(payload))
	}
}

// 上游在传输中途断掉时，不能把「长度正确但内容空洞」的文件入库。
func TestParallelDownloadRejectsIncompleteAfterMidStreamFailure(t *testing.T) {
	payload := bytes.Repeat([]byte("payload!"), 1<<20) // 8 MiB
	etag := `"mid-stream"`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Method == http.MethodHead {
			return
		}
		rng := r.Header.Get("Range")
		var start, end int64
		if rng != "" {
			_, _ = fmt.Sscanf(rng, "bytes=%d-%d", &start, &end)
		}
		if end == 0 || end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		// 只发一半就断开连接
		half := payload[start : start+(end-start+1)/2]
		_, _ = w.Write(half)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()

	engine, manager := newDownloadEngine(t)
	url := srv.URL + "/broken.bin"
	key := cache.KeyFromURL(url)
	res, err := engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		ChunkSize: 1 << 20, Concurrency: 1,
	})
	if err == nil {
		t.Fatalf("mid-stream failure reported success: %+v", res)
	}
	if entry, ok := manager.Get(key, "huggingface"); ok {
		st, statErr := os.Stat(entry.FilePath)
		size := int64(-1)
		if statErr == nil {
			size = st.Size()
		}
		t.Fatalf("incomplete download committed (size=%d): %s", size, strings.TrimSpace(entry.SourceURL))
	}
}
