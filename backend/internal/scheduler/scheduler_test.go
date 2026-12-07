package scheduler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

func schedCfg(onInteractive string, resumeOnIdle bool) config.SchedulerConfig {
	return config.SchedulerConfig{
		Prefetch: config.PrefetchConfig{
			OnInteractive: onInteractive,
			ResumeOnIdle:  resumeOnIdle,
		},
	}
}

func newScheduler(t *testing.T, cfg config.SchedulerConfig) (*Scheduler, *ratelimit.Registry) {
	t.Helper()
	reg := ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 10, MaxConnections: 20}, 0.3)
	s := New(reg, func() config.SchedulerConfig { return cfg }, zap.NewNop())
	return s, reg
}

func TestBeginQueuesTask(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))

	id := s.Begin("pypi", "https://files.pythonhosted.org/packages/ab/cd/requests-2.31.0-py3-none-any.whl", PriorityPrefetch, false, false)
	if id == "" || !strings.HasPrefix(id, "https://") {
		t.Fatalf("id = %q", id)
	}
	list := s.List()
	if len(list) != 1 {
		t.Fatalf("list len = %d", len(list))
	}
	task := list[0]
	if task.Status != "queued" || task.Priority != "P2" || task.Platform != "pypi" {
		t.Fatalf("task = %+v", task)
	}
	if task.Label != "requests 2.31.0" {
		t.Fatalf("label = %q", task.Label)
	}
	if task.Detail != "requests-2.31.0-py3-none-any.whl" {
		t.Fatalf("detail = %q", task.Detail)
	}
	if url, ok := s.URLOf(id); !ok || url != task.URL {
		t.Fatalf("URLOf = %q, %v", url, ok)
	}
	if _, ok := s.URLOf("nope"); ok {
		t.Fatal("URLOf unknown id returned ok")
	}
}

func TestBeginPriorityLabels(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	pref := s.Begin("pypi", "https://example.com/p2", PriorityPrefetch, false, false)
	resume := s.Begin("pypi", "https://example.com/p1", PriorityResume, false, false)
	inter := s.Begin("pypi", "https://example.com/p0", PriorityInteractive, false, true)
	boost := s.Begin("pypi", "https://example.com/boost", PriorityInteractive, true, true)

	want := map[string]string{
		pref:   "P2",
		resume: "P1",
		inter:  "P0",
		boost:  "P0+",
	}
	list := s.List()
	if len(list) != len(want) {
		t.Fatalf("list len = %d, want %d", len(list), len(want))
	}
	for _, task := range list {
		if got := want[task.ID]; got != task.Priority {
			t.Fatalf("task %q priority = %q, want %q", task.ID, task.Priority, got)
		}
		if task.Priority == "P0+" && !task.Boosted {
			t.Fatal("P0+ task not marked Boosted")
		}
	}
}

func TestMarkTransitions(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	id := s.Begin("pypi", "https://example.com/a.whl", PriorityInteractive, false, true)

	s.MarkPreparing(id)
	task := s.List()[0]
	if task.Status != "preparing" || task.StartedAt.IsZero() {
		t.Fatalf("after preparing: %+v", task)
	}
	if task.WaitMs < 0 {
		t.Fatalf("wait_ms = %d", task.WaitMs)
	}

	// preparing → waiting（inflight 合并等待）
	s.MarkWaiting(id)
	if got := s.List()[0].Status; got != "waiting" {
		t.Fatalf("status = %q, want waiting", got)
	}

	s.MarkRunning(id)
	task = s.List()[0]
	if task.Status != "running" {
		t.Fatalf("status = %q", task.Status)
	}
	if s.InteractiveActive() != 1 {
		t.Fatalf("p0Active = %d, want 1", s.InteractiveActive())
	}

	s.UpdateProgress(id, 100, 1000)
	task = s.List()[0]
	if task.BytesDone != 100 || task.BytesTotal != 1000 {
		t.Fatalf("progress = %d/%d", task.BytesDone, task.BytesTotal)
	}

	s.End(id, nil)
	task = s.List()[0]
	if task.Status != "done" {
		t.Fatalf("status after end = %q", task.Status)
	}
	if s.InteractiveActive() != 0 {
		t.Fatalf("p0Active leaked: %d", s.InteractiveActive())
	}
	if task.ElapsedMs < 0 {
		t.Fatalf("elapsed_ms = %d", task.ElapsedMs)
	}
}

// 非法状态迁移必须被忽略，不能把 running 退回 queued。
func TestMarkTransitionsIgnoreInvalid(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	id := s.Begin("pypi", "https://example.com/a.whl", PriorityInteractive, false, true)
	s.MarkRunning(id)
	s.MarkPreparing(id)
	s.MarkWaiting(id)
	s.MarkHit(id)
	if got := s.List()[0].Status; got != "running" {
		t.Fatalf("status = %q, want running", got)
	}
	if s.InteractiveActive() != 1 {
		t.Fatalf("p0Active = %d", s.InteractiveActive())
	}

	// 未知 id 的调用应当是 no-op，不 panic
	s.MarkPreparing("ghost")
	s.MarkRunning("ghost")
	s.MarkWaiting("ghost")
	s.MarkHit("ghost")
	s.UpdateProgress("ghost", 1, 2)
	s.End("ghost", nil)
}

// 缓存 HIT 展示为 running，但不得占用 P0（否则每次命中都会把预取停掉）。
func TestMarkHitDoesNotTakeP0(t *testing.T) {
	s, reg := newScheduler(t, schedCfg("pause", false))
	id := s.Begin("pypi", "https://example.com/a.whl", PriorityInteractive, false, true)
	s.MarkHit(id)
	if got := s.List()[0].Status; got != "running" {
		t.Fatalf("status = %q", got)
	}
	if s.InteractiveActive() != 0 {
		t.Fatalf("hit took P0: %d", s.InteractiveActive())
	}
	if reg.Get("pypi").PrefetchPaused() {
		t.Fatal("hit paused prefetch")
	}
}

// 交互任务进入 running → 全局暂停预取（任一平台 P0 都暂停所有平台）。
func TestMarkRunningPausesPrefetchGlobally(t *testing.T) {
	s, reg := newScheduler(t, schedCfg("pause", false))
	if reg.Get("npm").PrefetchPaused() {
		t.Fatal("precondition: prefetch already paused")
	}
	id := s.Begin("pypi", "https://example.com/a.whl", PriorityInteractive, false, true)
	s.MarkPreparing(id)
	if reg.Get("npm").PrefetchPaused() {
		t.Fatal("preparing must not pause prefetch (short index requests)")
	}
	s.MarkRunning(id)
	for _, p := range []string{"pypi", "npm", "docker"} {
		if !reg.Get(p).PrefetchPaused() {
			t.Fatalf("platform %q not paused", p)
		}
	}
	s.End(id, nil)
	// OnInteractive=pause 但 ResumeOnIdle=false：不会自动恢复
	if !reg.Get("pypi").PrefetchPaused() {
		t.Fatal("prefetch resumed without ResumeOnIdle")
	}
}

// continue 模式：交互不能停预取，只能靠 taskReserve 保留槽位。
func TestContinueModeDoesNotPause(t *testing.T) {
	s, reg := newScheduler(t, schedCfg("continue", false))
	id := s.Begin("pypi", "https://example.com/a.whl", PriorityInteractive, false, true)
	s.MarkRunning(id)
	if reg.Get("pypi").PrefetchPaused() {
		t.Fatal("continue mode paused prefetch")
	}
	if s.InteractiveActive() != 1 {
		t.Fatalf("p0Active = %d", s.InteractiveActive())
	}
}

// 暂停时运行中的 P2 要降级为 P1，避免交互结束后预取仍被 P2 语义卡住。
func TestPauseDowngradesPrefetchToResume(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	p2 := s.Begin("pypi", "https://example.com/p2", PriorityPrefetch, false, false)
	s.MarkRunning(p2)

	p0 := s.Begin("pypi", "https://example.com/p0", PriorityInteractive, false, true)
	s.MarkRunning(p0)

	if got := priorityOf(s, p2); got != "P1" {
		t.Fatalf("P2 priority after pause = %q, want P1", got)
	}
	if s.ResumeCount() != 1 {
		t.Fatalf("ResumeCount = %d, want 1", s.ResumeCount())
	}
}

func priorityOf(s *Scheduler, id string) string {
	for _, t := range s.List() {
		if t.ID == id {
			return t.Priority
		}
	}
	return ""
}

func TestEndErrorAndCancelClassification(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))

	// 普通错误 → error + error_code
	failID := s.Begin("pypi", "https://example.com/fail", PriorityInteractive, false, true)
	s.MarkRunning(failID)
	s.End(failID, &downloader.FailError{Code: "disk_full", Msg: "no space", Class: downloader.ClassHard, Cause: errors.New("no space")})
	task := s.List()[0]
	if task.Status != "error" || task.ErrorCode != "disk_full" || task.Error == "" {
		t.Fatalf("error task = %+v", task)
	}

	// context.Canceled → cancelled，且不写 error 文案
	cancelID := s.Begin("pypi", "https://example.com/cancel", PriorityInteractive, false, true)
	s.MarkRunning(cancelID)
	s.End(cancelID, context.Canceled)
	for _, task := range s.List() {
		if task.ID == cancelID {
			if task.Status != "cancelled" || task.Error != "" {
				t.Fatalf("cancel task = %+v", task)
			}
		}
	}
}

// 已取消的任务不应被后续 End 改写成 done/error。
func TestEndDoesNotOverwriteCancelled(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	id := s.Begin("pypi", "https://example.com/x", PriorityPrefetch, false, false)
	s.MarkRunning(id)
	if _, ok := s.CancelTask(id); !ok {
		t.Fatal("cancel failed")
	}
	s.End(id, errors.New("late error"))
	if got := s.List()[0].Status; got != "cancelled" {
		t.Fatalf("status = %q, want cancelled", got)
	}
}

func TestCancelTaskByURLCancelsAllCopies(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	const u = "https://example.com/same"
	a := s.Begin("pypi", u, PriorityPrefetch, false, false)
	b := s.Begin("pypi", u, PriorityInteractive, false, true)
	c := s.Begin("pypi", "https://example.com/other", PriorityPrefetch, false, false)
	_ = c

	url, ok := s.CancelTask(u)
	if !ok || url != u {
		t.Fatalf("CancelTask = %q, %v", url, ok)
	}
	active := 0
	for _, task := range s.List() {
		if task.Status != "cancelled" && task.Status != "done" {
			active++
		}
		if task.ID == a || task.ID == b {
			if task.Status != "cancelled" {
				t.Fatalf("task %q status = %q", task.ID, task.Status)
			}
		}
	}
	if active != 1 {
		t.Fatalf("unrelated task cancelled, active = %d", active)
	}
}

// CancelPrefetch 只允许掐 P1/P2，绝不能误杀 P0 交互。
func TestCancelPrefetchSparesInteractive(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	p0 := s.Begin("pypi", "https://example.com/p0", PriorityInteractive, false, true)
	p2 := s.Begin("pypi", "https://example.com/p2", PriorityPrefetch, false, false)

	if _, ok := s.CancelPrefetch(p0); ok {
		t.Fatal("CancelPrefetch cancelled P0")
	}
	if _, ok := s.CancelPrefetch(p2); !ok {
		t.Fatal("CancelPrefetch did not cancel P2")
	}
	if got := priorityOf(s, p0); got == "" {
		t.Fatal("P0 task disappeared")
	}
}

func TestBindCancel(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	id := s.Begin("pypi", "https://example.com/x", PriorityPrefetch, false, false)
	ctx, cancel := context.WithCancel(context.Background())
	s.BindCancel(id, cancel)
	s.BindCancel("", func() {}) // 空 id 忽略
	s.BindCancel(id, nil)       // nil cancel 忽略（保留原绑定）
	if _, ok := s.CancelPrefetch(id); !ok {
		t.Fatal("cancel failed")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("bound cancel was not invoked")
	}

	// UnbindCancel 只移除登记，不触发取消
	id2 := s.Begin("pypi", "https://example.com/y", PriorityPrefetch, false, false)
	ctx2, cancel2 := context.WithCancel(context.Background())
	s.BindCancel(id2, cancel2)
	s.UnbindCancel(id2)
	s.UnbindCancel("ghost")
	s.CancelTask(id2)
	select {
	case <-ctx2.Done():
		t.Fatal("unbound cancel was invoked")
	default:
	}
}

func TestCancelMatchingFilters(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	p0 := s.Begin("pypi", "https://example.com/p0", PriorityInteractive, false, true)
	p2pypi := s.Begin("pypi", "https://example.com/p2", PriorityPrefetch, false, false)
	p2npm := s.Begin("npm", "https://example.com/p2npm", PriorityPrefetch, false, false)

	// 仅 pypi 的 P1/P2
	if n := s.CancelMatching(Match{Platform: "pypi", PrefetchOnly: true}, false); n != 1 {
		t.Fatalf("cancelled = %d, want 1", n)
	}
	if priorityOf(s, p2pypi) != "" && s.taskStatus(p2pypi) != "cancelled" {
		t.Fatalf("pypi prefetch not cancelled: %q", s.taskStatus(p2pypi))
	}
	if s.taskStatus(p0) != "running" && s.taskStatus(p0) != "queued" {
		t.Fatalf("P0 affected: %q", s.taskStatus(p0))
	}
	if s.taskStatus(p2npm) != "queued" {
		t.Fatalf("npm prefetch affected: %q", s.taskStatus(p2npm))
	}

	// 全部 P1/P2
	if n := s.CancelMatching(Match{PrefetchOnly: true}, false); n != 1 {
		t.Fatalf("cancelled all prefetch = %d, want 1", n)
	}
	// 全部（含 P0）
	if n := s.CancelAllActive(false); n != 1 {
		t.Fatalf("cancelled all = %d, want 1", n)
	}
	if got := s.taskStatus(p0); got != "cancelled" {
		t.Fatalf("P0 status = %q", got)
	}
}

func (s *Scheduler) taskStatus(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.tasks[id]; t != nil {
		return t.Status
	}
	return ""
}

func TestPurgePrefetchLeavesP0(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	p0 := s.Begin("pypi", "https://example.com/p0", PriorityInteractive, false, true)
	done := s.Begin("pypi", "https://example.com/done", PriorityPrefetch, false, false)
	s.End(done, nil)
	p2 := s.Begin("pypi", "https://example.com/p2", PriorityPrefetch, false, false)

	cancelled, cleared := s.PurgePrefetch("pypi")
	if cancelled != 1 {
		t.Fatalf("cancelled = %d, want 1", cancelled)
	}
	// clear 阶段清掉该平台全部终态：1 个已完成的 + 1 个刚取消的
	if cleared != 2 {
		t.Fatalf("cleared = %d, want 2", cleared)
	}
	statuses := map[string]string{}
	for _, task := range s.List() {
		statuses[task.ID] = task.Status
	}
	if _, ok := statuses[p2]; ok {
		t.Fatal("purged prefetch still listed")
	}
	if _, ok := statuses[done]; ok {
		t.Fatal("finished task not cleared")
	}
	if statuses[p0] == "" {
		t.Fatal("P0 removed by PurgePrefetch")
	}
}

func TestPurgeAllRemovesPlatformOnly(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	a := s.Begin("pypi", "https://example.com/a", PriorityInteractive, false, true)
	b := s.Begin("npm", "https://example.com/b", PriorityInteractive, false, true)

	cancelled, _ := s.PurgeAll("pypi")
	if cancelled != 1 {
		t.Fatalf("cancelled = %d", cancelled)
	}
	// 取消后同一次 purge 里会被当作终态清除
	if got := s.taskStatus(a); got != "" {
		t.Fatalf("pypi task still listed: %q", got)
	}
	if s.taskStatus(b) != "queued" {
		t.Fatalf("npm task affected: %q", s.taskStatus(b))
	}
}

func TestClearFinishedMatching(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	done := s.Begin("pypi", "https://example.com/done", PriorityPrefetch, false, false)
	s.End(done, nil)
	acting := s.Begin("pypi", "https://example.com/acting", PriorityPrefetch, false, false)
	other := s.Begin("npm", "https://example.com/other", PriorityPrefetch, false, false)
	s.End(other, nil)

	if n := s.ClearFinishedMatching("pypi"); n != 1 {
		t.Fatalf("cleared = %d, want 1", n)
	}
	if s.taskStatus(done) != "" {
		t.Fatal("pypi done task not cleared")
	}
	if s.taskStatus(other) != "done" {
		t.Fatalf("npm done task should remain: %q", s.taskStatus(other))
	}
	if s.taskStatus(acting) != "queued" {
		t.Fatalf("active task affected: %q", s.taskStatus(acting))
	}
	if n := s.ClearFinished(); n != 1 {
		t.Fatalf("clear all = %d, want 1", n)
	}
}

// 终态任务按 TTL 淘汰，失败任务保留更久但有数量上限。
func TestPruneFinishedTTLAndCap(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	old := time.Now().Add(-finishedTaskTTL - time.Minute)
	done := s.Begin("pypi", "https://example.com/old-done", PriorityPrefetch, false, false)
	s.End(done, nil)
	s.mu.Lock()
	s.tasks[done].UpdatedAt = old
	s.mu.Unlock()
	s.List() // List 顺带触发 prune
	if s.taskStatus(done) != "" {
		t.Fatal("expired done task not pruned")
	}

	oldErr := time.Now().Add(-errorTaskTTL - time.Minute)
	errID := s.Begin("pypi", "https://example.com/old-error", PriorityPrefetch, false, false)
	s.End(errID, errors.New("boom"))
	s.mu.Lock()
	s.tasks[errID].UpdatedAt = oldErr
	s.mu.Unlock()
	s.List()
	if s.taskStatus(errID) != "" {
		t.Fatal("expired error task not pruned")
	}

	// 超过 errorTaskMaxN 条失败任务时淘汰最旧的
	for i := 0; i < errorTaskMaxN+10; i++ {
		id := s.Begin("pypi", "https://example.com/e"+string(rune('a'+i%26))+string(rune('a'+i/26)), PriorityPrefetch, false, false)
		s.End(id, errors.New("x"))
	}
	s.List()
	errCount := 0
	for _, task := range s.List() {
		if task.Status == "error" {
			errCount++
		}
	}
	if errCount > errorTaskMaxN {
		t.Fatalf("error tasks = %d, want <= %d", errCount, errorTaskMaxN)
	}
}

func TestPrefetchMayRun(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	p2 := s.Begin("pypi", "https://example.com/p2", PriorityPrefetch, false, false)
	if !s.PrefetchMayRun(p2) {
		t.Fatal("P2 should run when no P1")
	}
	// 同平台存在活跃 P1 → P2 必须让路
	if _, err := s.Begin("pypi", "https://example.com/p1", PriorityResume, false, false), error(nil); err != nil {
		t.Fatal(err)
	}
	if s.PrefetchMayRun(p2) {
		t.Fatal("P2 allowed while P1 active on same platform")
	}
	// 其他平台的 P1 不影响
	if _, err := s.Begin("npm", "https://example.com/n1", PriorityResume, false, false), error(nil); err != nil {
		t.Fatal(err)
	}
	other := s.Begin("docker", "https://example.com/d2", PriorityPrefetch, false, false)
	if !s.PrefetchMayRun(other) {
		t.Fatal("P2 on docker blocked by npm P1")
	}
	// 未知任务不阻断
	if !s.PrefetchMayRun("ghost") {
		t.Fatal("unknown task id blocked")
	}
}

func TestUpdateProgressThrottle(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", false))
	id := s.Begin("pypi", "https://example.com/x", PriorityPrefetch, false, false)
	s.MarkRunning(id)

	s.UpdateProgress(id, 1<<20, 4<<20)
	// 200ms 内的小幅进度应被忽略（减少仪表盘轮询期间的锁竞争）
	s.UpdateProgress(id, 1<<20+100, 4<<20)
	if got := s.List()[0].BytesDone; got != 1<<20 {
		t.Fatalf("throttled update applied: %d", got)
	}
	// 总量变化是强制更新
	s.UpdateProgress(id, 1<<20+100, 8<<20)
	if got := s.List()[0].BytesTotal; got != 8<<20 {
		t.Fatalf("total not updated: %d", got)
	}
	// 负值归零
	s.UpdateProgress(id, -1, -1)
	task := s.List()[0]
	if task.BytesDone != 0 || task.BytesTotal != 0 {
		t.Fatalf("negative progress not clamped: %+v", task)
	}
}

func TestTaskDisplayAndDockerBlob(t *testing.T) {
	cases := []struct {
		url, label, detail string
	}{
		{"", "-", ""},
		{"requests>=2", "requests>=2", ""},
		{"https://example.com/path/file.whl", "file.whl", ""},
		// Docker blob 的 label 走 PyPI 文件名兜底（见下方 dockerBlobDisplay 单独用例）
		{"https://registry-1.docker.io/v2/library/ubuntu/blobs/sha256:0123456789abcdef0123", "sha256:0123456789abcdef0123", ""},
	}
	for _, c := range cases {
		label, detail := taskDisplay(c.url)
		if label != c.label || detail != c.detail {
			t.Errorf("taskDisplay(%q) = %q/%q, want %q/%q", c.url, label, detail, c.label, c.detail)
		}
	}
	if l, d := dockerBlobDisplay("/v2/library/ubuntu/blobs/sha256:0123456789abcdef0123"); l != "library/ubuntu@sha256:0123456789ab…" || d != "sha256:0123456789abcdef0123" {
		t.Fatalf("dockerBlobDisplay = %q/%q", l, d)
	}
	if l, d := dockerBlobDisplay("/v2/x/y"); l != "" || d != "" {
		t.Fatalf("non-blob path: %q/%q", l, d)
	}
}

func TestClassifiers(t *testing.T) {
	if !isCancelErr(context.Canceled) {
		t.Fatal("context.Canceled not recognised")
	}
	if !isCancelErr(errors.New("context canceled")) {
		t.Fatal("string cancel not recognised")
	}
	if isCancelErr(nil) || isCancelErr(errors.New("boom")) {
		t.Fatal("false positive cancel classification")
	}
	if isCancelErr(&downloader.FailError{Class: downloader.ClassCancel, Cause: errors.New("x")}) != true {
		t.Fatal("ClassCancel not recognised")
	}
	if got := extractErrorCode(nil); got != "" {
		t.Fatalf("nil code = %q", got)
	}
	if got := extractErrorCode(&downloader.FailError{Code: "x"}); got != "x" {
		t.Fatalf("code = %q", got)
	}
	for _, p := range []string{"P1", "P2"} {
		if !isPrefetchCancellable(p) {
			t.Fatalf("%s should be cancellable", p)
		}
	}
	for _, p := range []string{"P0", "P0+"} {
		if isPrefetchCancellable(p) {
			t.Fatalf("%s must not be treated as prefetch", p)
		}
	}
}

func TestMatchMatchTask(t *testing.T) {
	task := &TaskInfo{Platform: "pypi", Priority: "P2"}
	if !(Match{}).matchTask(task) {
		t.Fatal("empty match should accept")
	}
	if !(Match{Platform: "pypi", PrefetchOnly: true}).matchTask(task) {
		t.Fatal("expected match")
	}
	if (Match{Platform: "npm"}).matchTask(task) {
		t.Fatal("platform filter ignored")
	}
	if (Match{PrefetchOnly: true}).matchTask(&TaskInfo{Platform: "pypi", Priority: "P0"}) {
		t.Fatal("prefetchOnly accepted P0")
	}
	if (Match{}).matchTask(nil) {
		t.Fatal("nil task matched")
	}
}

// 空闲恢复：全局无 P0 才解除所有平台的暂停；有 P0 时保持暂停。
func TestApplyPrefetchResumeIdle(t *testing.T) {
	s, reg := newScheduler(t, schedCfg("pause", true))
	for _, p := range []string{"pypi", "npm"} {
		reg.Get(p).SetPrefetchPaused(true)
	}

	id := s.Begin("pypi", "https://example.com/p0", PriorityInteractive, false, true)
	s.MarkRunning(id)
	s.applyPrefetchResumeIdlePlatforms()
	if !reg.Get("pypi").PrefetchPaused() {
		t.Fatal("resumed while P0 active")
	}

	s.End(id, nil)
	s.applyPrefetchResumeIdlePlatforms()
	for _, p := range []string{"pypi", "npm", "docker"} {
		if reg.Get(p).PrefetchPaused() {
			t.Fatalf("platform %q still paused after idle", p)
		}
	}

	// ResumeOnIdle=false 时不得恢复
	s2, reg2 := newScheduler(t, schedCfg("pause", false))
	reg2.Get("pypi").SetPrefetchPaused(true)
	s2.applyPrefetchResumeIdlePlatforms()
	if !reg2.Get("pypi").PrefetchPaused() {
		t.Fatal("resumed with ResumeOnIdle=false")
	}
}

func TestCancelResumeTimer(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", true))
	// 直接武装一个长延时定时器，验证 cancelResumeTimer 会停掉它
	s.resumeMu.Lock()
	s.resumeTimer = time.AfterFunc(time.Hour, func() {})
	s.resumeMu.Unlock()
	s.cancelResumeTimer()
	s.resumeMu.Lock()
	if s.resumeTimer != nil {
		t.Fatal("timer not cleared")
	}
	s.resumeMu.Unlock()
	s.cancelResumeTimer() // 幂等
}
