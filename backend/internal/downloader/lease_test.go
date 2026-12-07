package downloader

import (
	"context"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

func leaseLimiter(t *testing.T, maxConcurrent int) *ratelimit.PlatformLimiter {
	t.Helper()
	reg := ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: maxConcurrent, MaxConnections: maxConcurrent}, 0.3)
	return reg.Get("pypi")
}

func leaseEngine() *Engine {
	return &Engine{}
}

func TestPrefetchLeaseNilSafety(t *testing.T) {
	var l *prefetchLease
	l.release()
	l.close()
	if err := l.ensureHeld(context.Background()); err != nil {
		t.Fatalf("nil lease ensureHeld = %v", err)
	}
	// 预取开关未启用时，各入口都应返回 nil。
	engine := leaseEngine()
	if got := engine.prefetchAllow(Options{}); got != nil {
		t.Fatal("non-prefetch should have no gate")
	}
	engine.prefetchGate = func(string) bool { return true }
	if got := engine.prefetchAllow(Options{Prefetch: false, TaskID: "t"}); got != nil {
		t.Fatal("interactive should have no gate")
	}
	if got := engine.prefetchAllow(Options{Prefetch: true}); got != nil {
		t.Fatal("task without id should have no gate")
	}
	gate := engine.prefetchAllow(Options{Prefetch: true, TaskID: "t"})
	if gate == nil || !gate() {
		t.Fatal("gate should call through")
	}
}

func TestAcquireTaskSlotErrors(t *testing.T) {
	engine := leaseEngine()
	if err := engine.acquireTaskSlot(context.Background(), nil, Options{}); err == nil {
		t.Fatal("nil limiter should error")
	}
}

func TestAcquireTaskSlotInteractiveReleases(t *testing.T) {
	engine := leaseEngine()
	pl := leaseLimiter(t, 1)
	opt := Options{Platform: "pypi"}
	if err := engine.acquireTaskSlot(context.Background(), pl, opt); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := engine.acquireTaskSlot(ctx, pl, opt); err == nil {
		t.Fatal("second interactive acquire should block while first holds slot")
	}
	pl.ReleaseTask(false)
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if err := engine.acquireTaskSlot(ctx2, pl, opt); err != nil {
		t.Fatalf("slot not released: %v", err)
	}
	pl.ReleaseTask(false)
}

func TestAcquireTaskSlotPrefetchWaitsForPause(t *testing.T) {
	engine := leaseEngine()
	pl := leaseLimiter(t, 2)
	pl.SetPrefetchPaused(true)
	opt := Options{Platform: "pypi", Prefetch: true}

	done := make(chan error, 1)
	go func() { done <- engine.acquireTaskSlot(context.Background(), pl, opt) }()
	select {
	case err := <-done:
		t.Fatalf("acquired while paused: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	pl.SetPrefetchPaused(false)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("acquire after resume: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("acquire did not resume")
	}
	pl.ReleaseTask(false)
}

func TestAcquireTaskSlotPrefetchGateAndCancel(t *testing.T) {
	engine := leaseEngine()
	pl := leaseLimiter(t, 2)
	var allow bool
	engine.prefetchGate = func(string) bool { return allow }
	opt := Options{Platform: "pypi", Prefetch: true, TaskID: "task-1"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.acquireTaskSlot(ctx, pl, opt) }()
	select {
	case err := <-done:
		t.Fatalf("acquired with closed gate: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected ctx cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation ignored")
	}

	allow = true
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if err := engine.acquireTaskSlot(ctx2, pl, opt); err != nil {
		t.Fatal(err)
	}
	pl.ReleaseTask(false)
}

func TestPrefetchLeaseReleaseReacquire(t *testing.T) {
	engine := leaseEngine()
	pl := leaseLimiter(t, 1)
	opt := Options{Platform: "pypi", Prefetch: true}
	if err := engine.acquireTaskSlot(context.Background(), pl, opt); err != nil {
		t.Fatal(err)
	}
	lease := newPrefetchLease(engine, pl, opt)
	lease.release()
	lease.release() // 幂等

	// 槽已释放，另一个任务可拿到。
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := engine.acquireTaskSlot(ctx, pl, opt); err != nil {
		t.Fatalf("slot not released: %v", err)
	}
	pl.ReleaseTask(false)

	if err := lease.ensureHeld(context.Background()); err != nil {
		t.Fatal(err)
	}
	lease.close()
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if err := engine.acquireTaskSlot(ctx2, pl, opt); err != nil {
		t.Fatalf("slot not released after close: %v", err)
	}
	pl.ReleaseTask(false)
}

func TestPrefetchLeaseEnsureHeldCancel(t *testing.T) {
	engine := leaseEngine()
	pl := leaseLimiter(t, 1)
	opt := Options{Platform: "pypi", Prefetch: true}
	if err := engine.acquireTaskSlot(context.Background(), pl, opt); err != nil {
		t.Fatal(err)
	}
	lease := newPrefetchLease(engine, pl, opt)
	lease.release()
	pl.SetPrefetchPaused(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lease.ensureHeld(ctx) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("ensureHeld ignored cancellation")
	}
	pl.SetPrefetchPaused(false)
	lease.close()
}

func TestWaitPrefetchGate(t *testing.T) {
	engine := leaseEngine()
	pl := leaseLimiter(t, 1)
	// 非预取直接放行。
	if held, err := engine.waitPrefetchGate(context.Background(), pl, Options{}, nil, nil); held || err != nil {
		t.Fatalf("interactive held=%v err=%v", held, err)
	}
	// pl 为 nil 也直接放行。
	if held, err := engine.waitPrefetchGate(context.Background(), nil, Options{Prefetch: true}, nil, nil); held || err != nil {
		t.Fatalf("nil limiter held=%v err=%v", held, err)
	}

	opt := Options{Platform: "pypi", Prefetch: true}
	if err := engine.acquireTaskSlot(context.Background(), pl, opt); err != nil {
		t.Fatal(err)
	}
	lease := newPrefetchLease(engine, pl, opt)
	pl.SetPrefetchPaused(true)
	blocked := make(chan struct{}, 1)
	done := make(chan error, 1)
	var gotHeld bool
	go func() {
		held, err := engine.waitPrefetchGate(context.Background(), pl, opt, lease, func() { blocked <- struct{}{} })
		gotHeld = held
		done <- err
	}()
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("onBlocked not called")
	}
	// 等待期间槽应被释放，另一任务可以拿到。
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// pause 会挡住所有预取，这里用交互下载验证槽确实被释放。
	if err := engine.acquireTaskSlot(ctx, pl, Options{Platform: "pypi"}); err != nil {
		t.Fatalf("lease did not release task slot: %v", err)
	}
	pl.ReleaseTask(false)
	pl.SetPrefetchPaused(false)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		if !gotHeld {
			t.Fatal("held should be true after blocking")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("gate did not resume")
	}
	lease.close()
}

func TestWaitPrefetchGateCancelWhileBlocked(t *testing.T) {
	engine := leaseEngine()
	pl := leaseLimiter(t, 1)
	opt := Options{Platform: "pypi", Prefetch: true}
	if err := engine.acquireTaskSlot(context.Background(), pl, opt); err != nil {
		t.Fatal(err)
	}
	lease := newPrefetchLease(engine, pl, opt)
	pl.SetPrefetchPaused(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := engine.waitPrefetchGate(ctx, pl, opt, lease, nil)
		done <- err
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("gate ignored cancellation")
	}
	pl.SetPrefetchPaused(false)
	lease.close()
}
