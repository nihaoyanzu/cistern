package ratelimit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func cfg(maxTask, maxConn int, mbps float64) config.RateLimitConfig {
	return config.RateLimitConfig{BandwidthMbps: mbps, MaxConcurrent: maxTask, MaxConnections: maxConn}
}

func newRegistry(maxTask, maxConn int, mbps float64) *Registry {
	return NewRegistry(cfg(maxTask, maxConn, mbps), 0.3)
}

func shortCtx(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestRegistryPrecreatesPlatforms(t *testing.T) {
	r := newRegistry(10, 80, 0)
	for _, name := range []string{"pypi", "npm", "docker", "goproxy", "huggingface", "maven"} {
		pl := r.Get(name)
		if pl == nil {
			t.Fatalf("platform %q missing", name)
		}
		if pl.name != name {
			t.Fatalf("limiter name = %q, want %q", pl.name, name)
		}
	}
	if got := r.Get(""); got.name != "other" {
		t.Fatalf("empty platform -> %q, want other", got.name)
	}
	// 同名必须复用同一实例，否则限速器状态（暂停/活跃计数）会分裂
	if r.Get("pypi") != r.Get("pypi") {
		t.Fatal("Get returned different limiter instances")
	}
	if r.Get("pypi") == r.Get("npm") {
		t.Fatal("different platforms share a limiter")
	}
	if got := r.IdleRatio(); got != 0.3 {
		t.Fatalf("IdleRatio = %v", got)
	}
	r.SetIdleRatio(0.5)
	if got := r.IdleRatio(); got != 0.5 {
		t.Fatalf("IdleRatio after set = %v", got)
	}
	r.SetIdleRatio(-1) // 非法值忽略
	if got := r.IdleRatio(); got != 0.5 {
		t.Fatalf("IdleRatio accepted invalid value: %v", got)
	}
}

func TestAuxiliarySizing(t *testing.T) {
	boost := map[int]int{1: 1, 5: 2, 10: 2, 25: 5, 100: 20}
	for in, want := range boost {
		if got := boostSlotsFor(in); got != want {
			t.Errorf("boostSlotsFor(%d) = %d, want %d", in, got, want)
		}
	}
	reserved := map[int]int{1: 1, 4: 2, 10: 8, 20: 8, 80: 8}
	for in, want := range reserved {
		if got := connReservedFor(in); got != want {
			t.Errorf("connReservedFor(%d) = %d, want %d", in, got, want)
		}
	}
	interactive := map[int]int{1: 1, 10: 2, 20: 2, 100: 10}
	for in, want := range interactive {
		if got := interactiveReserveFor(in); got != want {
			t.Errorf("interactiveReserveFor(%d) = %d, want %d", in, got, want)
		}
	}
	// 保留位绝不能吃掉全部容量
	for maxTask := 1; maxTask <= 200; maxTask++ {
		if r := interactiveReserveFor(maxTask); r < 1 || r > maxTask {
			t.Fatalf("interactiveReserveFor(%d) = %d out of range", maxTask, r)
		}
		if b := boostSlotsFor(maxTask); b < 1 || b > maxTask {
			t.Fatalf("boostSlotsFor(%d) = %d out of range", maxTask, b)
		}
	}
}

func TestAcquireTaskRespectsMaxConcurrent(t *testing.T) {
	pl := newRegistry(2, 80, 0).Get("pypi")
	if err := pl.AcquireTask(context.Background(), false, true); err != nil {
		t.Fatal(err)
	}
	if err := pl.AcquireTask(context.Background(), false, true); err != nil {
		t.Fatal(err)
	}
	if err := pl.AcquireTask(shortCtx(t, 60*time.Millisecond), false, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("third acquire err = %v, want deadline exceeded", err)
	}
	pl.ReleaseTask(false)
	if err := pl.AcquireTask(shortCtx(t, time.Second), false, true); err != nil {
		t.Fatalf("acquire after release: %v", err)
	}

	// 多余的 Release 不能把计数压成负数（否则后续会超额放行）
	pl.ReleaseTask(false)
	pl.ReleaseTask(false)
	pl.ReleaseTask(true)
	pl.mu.Lock()
	active, boostActive := pl.activeTasks, pl.activeBoost
	pl.mu.Unlock()
	if active < 0 || boostActive < 0 {
		t.Fatalf("counters went negative: tasks=%d boost=%d", active, boostActive)
	}
}

func TestAcquireTaskBoostSlots(t *testing.T) {
	pl := newRegistry(10, 80, 0).Get("npm") // boostSlots = 2
	for i := 0; i < 2; i++ {
		if err := pl.AcquireTask(context.Background(), true, true); err != nil {
			t.Fatalf("boost acquire %d: %v", i, err)
		}
	}
	if err := pl.AcquireTask(shortCtx(t, 60*time.Millisecond), true, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("boost over limit err = %v", err)
	}
	// 普通槽按「activeTasks - activeBoost」单独计数：boost 是额外的插队池，
	// 因此普通槽仍可再拿满 10 个（总量会短暂超过 MaxConcurrent，属既有设计）。
	for i := 0; i < 10; i++ {
		if err := pl.AcquireTask(context.Background(), false, false); err != nil {
			t.Fatalf("normal acquire %d: %v", i, err)
		}
	}
	if err := pl.AcquireTask(shortCtx(t, 60*time.Millisecond), false, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("normal over limit err = %v", err)
	}
}

// continue-on-interactive 模式：非交互必须给交互留槽，否则预取能把交互饿死。
func TestAcquireTaskInteractiveReserve(t *testing.T) {
	pl := newRegistry(10, 80, 0).Get("pypi") // reserve = 2 → 非交互上限 8
	pl.taskReserve = true

	for i := 0; i < 8; i++ {
		if err := pl.AcquireTask(context.Background(), false, false); err != nil {
			t.Fatalf("prefetch acquire %d: %v", i, err)
		}
	}
	if err := pl.AcquireTask(shortCtx(t, 6*time.Millisecond), false, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("prefetch ate reserved slots: err = %v", err)
	}
	// 交互仍可拿到保留的 2 个槽
	if err := pl.AcquireTask(context.Background(), false, true); err != nil {
		t.Fatalf("interactive acquire: %v", err)
	}
	if err := pl.AcquireTask(context.Background(), false, true); err != nil {
		t.Fatalf("interactive acquire 2: %v", err)
	}
	// 交互也不能突破总上限
	if err := pl.AcquireTask(shortCtx(t, 60*time.Millisecond), false, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("interactive exceeded max: err = %v", err)
	}
}

func TestAcquireTaskContextCancel(t *testing.T) {
	pl := newRegistry(1, 80, 0).Get("maven")
	if err := pl.AcquireTask(context.Background(), false, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := pl.AcquireTask(ctx, false, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
}

// 连接数：非交互只能占 maxConn-reserved，交互可占满全部。
func TestAcquireConnReservedForNonInteractive(t *testing.T) {
	pl := newRegistry(10, 4, 0).Get("docker") // reserved = 2 → 非交互上限 2
	if err := pl.AcquireConn(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := pl.AcquireConn(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := pl.AcquireConn(shortCtx(t, 60*time.Millisecond), false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("non-interactive over limit err = %v", err)
	}
	if err := pl.AcquireConn(context.Background(), true); err != nil {
		t.Fatalf("interactive conn: %v", err)
	}
	if err := pl.AcquireConn(context.Background(), true); err != nil {
		t.Fatalf("interactive conn 2: %v", err)
	}
	if err := pl.AcquireConn(shortCtx(t, 60*time.Millisecond), true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("interactive over max err = %v", err)
	}

	for i := 0; i < 10; i++ { // 多余释放不能 panic / 负数
		pl.ReleaseConn()
	}
	pl.mu.Lock()
	active := pl.activeConns
	pl.mu.Unlock()
	if active != 0 {
		t.Fatalf("activeConns = %d after over-release, want 0", active)
	}
	if err := pl.AcquireConn(context.Background(), false); err != nil {
		t.Fatalf("acquire after over-release: %v", err)
	}
}

// 热更新收窄连接上限：不能让在飞请求凭空多出槽位，也不能永久锁死。
func TestApplyConfigShrinksWithoutKillingActive(t *testing.T) {
	reg := newRegistry(20, 80, 0)
	pl := reg.Get("pypi")
	for i := 0; i < 10; i++ {
		if err := pl.AcquireConn(context.Background(), true); err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
	}

	reg.Update(cfg(20, 10, 0))
	if cap(pl.connSem) != 10 {
		t.Fatalf("connSem cap = %d, want 10", cap(pl.connSem))
	}
	if err := pl.AcquireConn(shortCtx(t, 40*time.Millisecond), true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire past new cap err = %v", err)
	}

	for i := 0; i < 9; i++ {
		pl.ReleaseConn()
	}
	if err := pl.AcquireConn(shortCtx(t, time.Second), false); err != nil {
		t.Fatalf("acquire after shrinking releases: %v", err)
	}
}

func TestUpdateAppliesToExistingLimiters(t *testing.T) {
	reg := newRegistry(10, 80, 0)
	pl := reg.Get("npm")
	reg.Update(cfg(3, 40, 0))
	snap := pl.Snapshot()
	if snap["max_concurrent"].(int) != 3 || snap["max_connections"].(int) != 40 {
		t.Fatalf("snapshot after update = %v/%v", snap["max_concurrent"], snap["max_connections"])
	}
	// 收窄后并发上限生效
	for i := 0; i < 3; i++ {
		if err := pl.AcquireTask(context.Background(), false, true); err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
	}
	if err := pl.AcquireTask(shortCtx(t, 40*time.Millisecond), false, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("over new max err = %v", err)
	}
}

func TestSetInteractiveTaskReservePropagates(t *testing.T) {
	reg := newRegistry(10, 80, 0)
	reg.SetInteractiveTaskReserve(true)
	if !reg.Get("pypi").taskReserve {
		t.Fatal("existing limiter did not receive taskReserve")
	}
	reg.SetInteractiveTaskReserve(false)
	if reg.Get("pypi").taskReserve {
		t.Fatal("taskReserve not cleared")
	}
}

func TestSetPrefetchPausedReportsChange(t *testing.T) {
	pl := newRegistry(10, 80, 0).Get("pypi")
	if pl.PrefetchPaused() {
		t.Fatal("new limiter should not be paused")
	}
	if !pl.SetPrefetchPaused(true) {
		t.Fatal("first pause should report change")
	}
	if pl.SetPrefetchPaused(true) {
		t.Fatal("duplicate pause reported change")
	}
	if !pl.PrefetchPaused() {
		t.Fatal("paused state lost")
	}
	if !pl.SetPrefetchPaused(false) {
		t.Fatal("resume should report change")
	}
	if pl.PrefetchPaused() {
		t.Fatal("resume state lost")
	}
}

func TestWaitNClass(t *testing.T) {
	pl := newRegistry(10, 80, 100).Get("pypi")
	// 交互类不做整形：必须立即返回
	start := time.Now()
	if err := pl.WaitNClass(context.Background(), 1<<20, ClassInteractive); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("interactive throttled: %v", d)
	}
	if err := pl.WaitNClass(context.Background(), 0, ClassPrefetch); err != nil {
		t.Fatalf("zero bytes should be no-op: %v", err)
	}
}

func TestWaitPrefetchUnlimitedIsNoop(t *testing.T) {
	pl := newRegistry(10, 80, 0).Get("pypi") // Mbps=0 → 不限速
	start := time.Now()
	if err := pl.WaitPrefetch(context.Background(), 8<<20, 0.3); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("unlimited prefetch delayed: %v", d)
	}
}

func TestWaitPrefetchHonorsContext(t *testing.T) {
	pl := newRegistry(10, 80, 1).Get("pypi") // 1Mbps → 1MB 需要 ~26s
	ctx := shortCtx(t, 80*time.Millisecond)
	start := time.Now()
	err := pl.WaitPrefetch(ctx, 1<<20, 0.3)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("context not honored promptly: %v", d)
	}
}

// 预估延迟按 idleRatio 缩放：比例越小，预取越慢。
func TestWaitPrefetchIdleRatioScaling(t *testing.T) {
	plA := newRegistry(10, 80, 8).Get("pypi")
	plB := newRegistry(10, 80, 8).Get("pypi")
	// 小包，走完整路径但不至于跑很久；只验证不报错且都能完成
	if err := plA.WaitPrefetch(context.Background(), 4<<10, 0.3); err != nil {
		t.Fatal(err)
	}
	if err := plB.WaitPrefetch(context.Background(), 4<<10, 1.0); err != nil {
		t.Fatal(err)
	}
	if _, _, n := plA.WaitStats(); n != 1 {
		t.Fatalf("wait samples = %d, want 1", n)
	}
}

func TestWaitStatsPercentiles(t *testing.T) {
	pl := newRegistry(10, 80, 0).Get("pypi")
	pl.mu.Lock()
	pl.waitSamples = []float64{0.4, 0.1, 0.5, 0.2, 0.3}
	pl.mu.Unlock()

	p50, p95, n := pl.WaitStats()
	if n != 5 {
		t.Fatalf("n = %d", n)
	}
	if p50 != 0.3 {
		t.Fatalf("p50 = %v, want 0.3", p50)
	}
	if p95 != 0.4 {
		t.Fatalf("p95 = %v, want 0.4", p95)
	}

	empty := newRegistry(10, 80, 0).Get("npm")
	if p50, p95, n := empty.WaitStats(); n != 0 || p50 != 0 || p95 != 0 {
		t.Fatalf("empty stats = %v/%v/%d", p50, p95, n)
	}
}

func TestSnapshotShape(t *testing.T) {
	pl := newRegistry(10, 80, 32).Get("pypi")
	snap := pl.Snapshot()
	for _, k := range []string{
		"platform", "bandwidth_mbps", "effective_bandwidth_mbps",
		"max_concurrent", "max_connections", "active_tasks", "active_boost",
		"boost_slots", "active_conns", "conn_reserved", "prefetch_paused",
		"rate_limit_wait_p50", "rate_limit_wait_p95", "rate_limit_wait_samples",
	} {
		if _, ok := snap[k]; !ok {
			t.Fatalf("snapshot missing key %q", k)
		}
	}
	if snap["platform"] != "pypi" {
		t.Fatalf("platform = %v", snap["platform"])
	}
	if snap["bandwidth_limited"] != true {
		t.Fatalf("bandwidth_limited = %v", snap["bandwidth_limited"])
	}

	all := newRegistry(10, 80, 0).Snapshots()
	if len(all) != 6 {
		t.Fatalf("snapshots = %d, want 6 precreated", len(all))
	}
	// 必须按平台名排序，UI 顺序才稳定
	for i := 1; i < len(all); i++ {
		if all[i-1]["platform"].(string) > all[i]["platform"].(string) {
			t.Fatalf("snapshots not sorted: %v then %v", all[i-1]["platform"], all[i]["platform"])
		}
	}
}
