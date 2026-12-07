package downloader

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

// 旧版会在下载开始时把临时文件预分配到完整长度，导致「只下了 295MB 的 38GB 文件」
// 在 stat 上和完整文件无法区分。现在改为不预分配：失败后残留大小即真实进度。
func TestParallelTempFileIsNotPreallocated(t *testing.T) {
	payload := bytes.Repeat([]byte("ab"), 4<<20) // 8 MiB
	engine, manager := newDownloadEngine(t)

	ctx, cancel := context.WithCancel(context.Background())
	var seen int64
	engine.client.Transport = rangeTransport(payload, func() bool {
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		time.Sleep(40 * time.Millisecond)
		return true
	})
	engine.headClient.Transport = engine.client.Transport

	url := "https://mirror.test/models/noprealloc.bin"
	key := cache.KeyFromURL(url)
	if _, err := engine.GetOrDownload(ctx, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
		ChunkSize: 256 * 1024, Concurrency: 1,
	}); err == nil {
		t.Fatal("cancelled download reported success")
	}

	tmp := manager.TempPath(key)
	seen = -1
	if st, err := os.Stat(tmp); err == nil {
		seen = st.Size()
	}
	if seen == int64(len(payload)) {
		t.Fatalf("temp file was preallocated to full length (%d bytes)", seen)
	}
	if _, ok := manager.Get(key, "huggingface"); ok {
		t.Fatal("partial download was committed")
	}
}

// 进度很低时失败应立刻回收临时文件，而不是留在磁盘上等定时清理。
func TestFailedDownloadWithLowProgressLeavesNoTemp(t *testing.T) {
	payload := bytes.Repeat([]byte("cd"), 2<<20) // 4 MiB
	engine, manager := newDownloadEngine(t)

	ctx, cancel := context.WithCancel(context.Background())
	engine.client.Transport = rangeTransport(payload, func() bool {
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		time.Sleep(40 * time.Millisecond)
		return true
	})
	engine.headClient.Transport = engine.client.Transport

	url := "https://mirror.test/models/lowprogress.bin"
	key := cache.KeyFromURL(url)
	_, _ = engine.GetOrDownload(ctx, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
		ChunkSize: 256 * 1024, Concurrency: 1,
	})

	if _, err := os.Stat(manager.TempPath(key)); !os.IsNotExist(err) {
		t.Fatalf("low-progress temp file left behind: %v", err)
	}
}
