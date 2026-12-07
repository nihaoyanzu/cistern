package prefetch

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

// 管理台会并发清理/取消预取，同时后台 worker 在读写队列：所有入口都必须无竞态。
func TestConcurrentCancelPurgeAndEnqueue(t *testing.T) {
	env := newPrefetchEnv(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	env.svc.Start(ctx)
	t.Cleanup(cancel)

	stop := make(chan struct{})
	var workers sync.WaitGroup
	for w := 0; w < 6; w++ {
		workers.Add(1)
		go func(w int) {
			defer workers.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				// 非法平台/URL 会在入队前被拒绝，不会真的触网
				_ = env.svc.EnqueuePlatform([]string{fmt.Sprintf("not-a-valid-item-%d-%d", w, i)}, "unknown-platform")
				_ = env.svc.Cancel(fmt.Sprintf("https://up.example/%d/%d.zip", w, i))
			}
		}(w)
	}
	var mgmt sync.WaitGroup
	for i := 0; i < 30; i++ {
		mgmt.Add(1)
		go func(i int) {
			defer mgmt.Done()
			switch i % 4 {
			case 0:
				_ = env.svc.CancelMatching("")
			case 1:
				_, _ = env.svc.Purge("pypi")
			case 2:
				_, _ = env.svc.PurgeAll("npm")
			case 3:
				env.svc.ClearDeferredMatching("")
			}
		}(i)
	}
	mgmt.Wait()
	close(stop)
	workers.Wait()
	time.Sleep(10 * time.Millisecond)
	_ = env.svc.PrepareShutdown()
	env.svc.ResumeAfterFailedRestart()
}

func TestConcurrentBackendWrappers(t *testing.T) {
	env := newPrefetchEnv(t, nil)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			env.svc.RememberDigest(fmt.Sprintf("https://up.example/%d", i), "")
			_, _, _, _ = env.svc.ProxyBytes(ctx, "GET", "://bad-url", nil, nil, "pypi", false)
			_, _ = env.svc.FetchMetadata(ctx, "://bad-url", "pypi", 0, false)
			_, _, _ = env.svc.FetchSimpleIndex(ctx, "://bad-url", "pypi", 0, false)
			_, _ = env.svc.PutBytes("", nil, "", 0, cache.Meta{})
		}(i)
	}
	wg.Wait()
}
