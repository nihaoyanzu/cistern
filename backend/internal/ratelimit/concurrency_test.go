package ratelimit

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestConcurrentAcquireRelease(t *testing.T) {
	reg := NewRegistry(config.RateLimitConfig{MaxConcurrent: 8, MaxConnections: 16, BandwidthMbps: 0}, 0.3)
	pl := reg.Get("pypi")

	const workers = 32
	var wg sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for j := 0; j < 20; j++ {
				interactive := i%2 == 0
				boost := j%5 == 0
				if err := pl.AcquireTask(ctx, boost, interactive); err != nil {
					failures.Add(1)
					return
				}
				if err := pl.AcquireConn(ctx, interactive); err != nil {
					pl.ReleaseTask(boost)
					failures.Add(1)
					return
				}
				pl.ReleaseConn()
				pl.ReleaseTask(boost)
			}
		}(i)
	}
	// 并发读取统计/快照与配置更新
	stop := make(chan struct{})
	var reader sync.WaitGroup
	reader.Add(1)
	go func() {
		defer reader.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = pl.Snapshot()
				_, _, _ = pl.WaitStats()
				_ = pl.PrefetchPaused()
			}
		}
	}()
	wg.Wait()
	close(stop)
	reader.Wait()

	if n := failures.Load(); n != 0 {
		t.Fatalf("%d acquire failures", n)
	}
	// 全部释放后不得留下占用（通过再次拿满槽位验证）
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for i := 0; i < 8; i++ {
		if err := pl.AcquireTask(ctx, false, true); err != nil {
			t.Fatalf("task slot %d leaked: %v", i, err)
		}
	}
	for i := 0; i < 8; i++ {
		pl.ReleaseTask(false)
	}
	for i := 0; i < 16; i++ {
		if err := pl.AcquireConn(ctx, true); err != nil {
			t.Fatalf("conn slot %d leaked: %v", i, err)
		}
	}
	for i := 0; i < 16; i++ {
		pl.ReleaseConn()
	}
}

func TestConcurrentUpdateAndAcquire(t *testing.T) {
	reg := NewRegistry(config.RateLimitConfig{MaxConcurrent: 6, MaxConnections: 12}, 0.3)
	pl := reg.Get("npm")
	stop := make(chan struct{})
	var reader sync.WaitGroup
	reader.Add(1)
	go func() {
		defer reader.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			reg.Update(config.RateLimitConfig{MaxConcurrent: 6 + i%3, MaxConnections: 12 + i%4})
			reg.SetIdleRatio(0.2 + float64(i%5)/10)
			reg.SetInteractiveTaskReserve(i%2 == 0)
			_ = reg.Snapshots()
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for j := 0; j < 30; j++ {
				interactive := i%3 == 0
				boost := j%4 == 0
				if err := pl.AcquireTask(ctx, boost, interactive); err != nil {
					t.Errorf("task: %v", err)
					return
				}
				if err := pl.AcquireConn(ctx, interactive); err != nil {
					pl.ReleaseTask(boost)
					t.Errorf("conn: %v", err)
					return
				}
				pl.ReleaseConn()
				pl.ReleaseTask(boost)
			}
		}(i)
	}
	wg.Wait()
	close(stop)
	reader.Wait()
}

func TestConcurrentPauseAndAcquire(t *testing.T) {
	reg := NewRegistry(config.RateLimitConfig{MaxConcurrent: 4, MaxConnections: 8}, 0.3)
	pl := reg.Get("docker")
	stop := make(chan struct{})
	var toggler sync.WaitGroup
	toggler.Add(1)
	go func() {
		defer toggler.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			pl.SetPrefetchPaused(i%2 == 0)
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for j := 0; j < 20; j++ {
				if err := pl.AcquireTask(ctx, false, j%2 == 0); err != nil {
					t.Errorf("acquire: %v", err)
					return
				}
				pl.ReleaseTask(false)
			}
		}()
	}
	wg.Wait()
	close(stop)
	toggler.Wait()
}

func BenchmarkAcquireTaskRelease(b *testing.B) {
	reg := NewRegistry(config.RateLimitConfig{MaxConcurrent: 64, MaxConnections: 128}, 0.3)
	pl := reg.Get("pypi")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := pl.AcquireTask(ctx, false, true); err != nil {
			b.Fatal(err)
		}
		pl.ReleaseTask(false)
	}
}

func BenchmarkAcquireTaskParallel(b *testing.B) {
	reg := NewRegistry(config.RateLimitConfig{MaxConcurrent: 256, MaxConnections: 512}, 0.3)
	pl := reg.Get("pypi")
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := pl.AcquireTask(context.Background(), false, true); err != nil {
				b.Fatal(err)
			}
			pl.ReleaseTask(false)
		}
	})
}

func BenchmarkAcquireConnRelease(b *testing.B) {
	reg := NewRegistry(config.RateLimitConfig{MaxConcurrent: 64, MaxConnections: 128}, 0.3)
	pl := reg.Get("pypi")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := pl.AcquireConn(ctx, true); err != nil {
			b.Fatal(err)
		}
		pl.ReleaseConn()
	}
}

func BenchmarkWaitPrefetchNoLimit(b *testing.B) {
	reg := NewRegistry(config.RateLimitConfig{BandwidthMbps: 0}, 0.3)
	pl := reg.Get("pypi")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := pl.WaitPrefetch(ctx, 64<<10, 0.3); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSnapshot(b *testing.B) {
	reg := NewRegistry(config.RateLimitConfig{MaxConcurrent: 8, MaxConnections: 16}, 0.3)
	for i := 0; i < 6; i++ {
		_ = reg.Get(fmt.Sprintf("p%d", i))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = reg.Snapshots()
	}
}
