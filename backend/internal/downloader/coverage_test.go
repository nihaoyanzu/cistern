package downloader

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

func newDownloadEngine(t testing.TB) (*Engine, *cache.Manager) {
	t.Helper()
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	engine := New(manager, ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 8, MaxConnections: 8}, 0.3), "", nil, nil, nil)
	return engine, manager
}

// rangeTransport 模拟支持 Range 的上游；onGet 可选用于在分块请求中做手脚。
func rangeTransport(payload []byte, onGet func() bool) integrityRoundTripFunc {
	var mu sync.Mutex
	return func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Content-Length", fmt.Sprint(len(payload)))
		h.Set("ETag", `"stable"`)
		if r.Method != http.MethodGet {
			return &http.Response{
				StatusCode: http.StatusOK, Header: h,
				Body: io.NopCloser(bytes.NewReader(nil)), ContentLength: int64(len(payload)), Request: r,
			}, nil
		}
		mu.Lock()
		skip := onGet != nil && !onGet()
		mu.Unlock()
		if skip {
			return nil, fmt.Errorf("test: abort request")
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

func rangeForTestRange(header string, size int64) (int64, int64) {
	var start, end int64
	if _, err := fmt.Sscanf(header, "bytes=%d-%d", &start, &end); err != nil {
		return 0, size - 1
	}
	if end >= size {
		end = size - 1
	}
	return start, end
}

// 并行下载会在本地按完整长度 Truncate 预分配，因此「残缺文件」在 stat 上看起来和完整文件一样长。
// 一旦在覆盖不全时入库，后续所有 HIT 都会把带空洞的文件当完整内容发出去（实测出现过 38GB 条目
// 只有约 295MB 真实数据）。这里保证：覆盖不足时绝不入库。
func TestParallelDownloadDoesNotCommitPartialFileOnCancel(t *testing.T) {
	payload := bytes.Repeat([]byte("abcdefgh"), 128*1024) // 1 MiB
	engine, manager := newDownloadEngine(t)

	ctx, cancel := context.WithCancel(context.Background())
	var served atomic.Int32
	engine.client.Transport = rangeTransport(payload, func() bool {
		if served.Add(1) == 1 {
			// 首个分块落地后取消：模拟客户端取消 / 任务取消 / 停机
			go func() {
				time.Sleep(20 * time.Millisecond)
				cancel()
			}()
		}
		time.Sleep(30 * time.Millisecond)
		return true
	})
	engine.headClient.Transport = engine.client.Transport

	url := "https://mirror.test/models/big.gguf"
	key := cache.KeyFromURL(url)
	_, err := engine.GetOrDownload(ctx, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
		ChunkSize: 64 * 1024, Concurrency: 1,
	})
	if err == nil {
		t.Fatal("cancelled download reported success")
	}
	if entry, ok := manager.Get(key, "huggingface"); ok {
		size := int64(-1)
		if st, statErr := os.Stat(entry.FilePath); statErr == nil {
			size = st.Size()
		}
		t.Fatalf("partial download was committed as a complete cache entry: size=%d", size)
	}
}

// 上下文在进入分块阶段前就已取消时，调度循环会直接 break 且没有分块级错误，
// 修复前会走到 Put，把一个全空洞的预分配文件当成完整缓存。
func TestParallelDownloadRejectsUncoveredBytes(t *testing.T) {
	payload := bytes.Repeat([]byte("xyz12345"), 64*1024) // 512 KiB
	engine, manager := newDownloadEngine(t)

	ctx, cancel := context.WithCancel(context.Background())
	transport := rangeTransport(payload, nil)
	engine.client.Transport = integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return nil, fmt.Errorf("test: no chunk may be fetched")
		}
		resp, err := transport(r)
		cancel() // HEAD 之后立刻取消
		return resp, err
	})
	engine.headClient.Transport = engine.client.Transport

	url := "https://mirror.test/models/uncovered.gguf"
	key := cache.KeyFromURL(url)
	_, err := engine.GetOrDownload(ctx, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		ChunkSize: 64 * 1024, Concurrency: 1,
	})
	if err == nil {
		t.Fatal("download with zero coverage reported success")
	}
	if entry, ok := manager.Get(key, "huggingface"); ok {
		t.Fatalf("uncovered file committed as complete entry: size=%d", entry.Size)
	}
}
