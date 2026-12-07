package scheduler

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

func newBenchScheduler(b *testing.B) *Scheduler {
	b.Helper()
	reg := ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 64, MaxConnections: 128}, 0.3)
	return New(reg, func() config.SchedulerConfig { return schedCfg("pause", false) }, zap.NewNop())
}

// 调度器是所有请求的必经点：Begin/UpdateProgress/End 必须能在高并发下无竞态。
func TestConcurrentTaskLifecycle(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", true))

	const workers = 16
	const perWorker = 40
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				prio := PriorityInteractive
				if i%3 == 0 {
					prio = PriorityPrefetch
				}
				rawURL := fmt.Sprintf("https://files.pythonhosted.org/packages/%d/%d/pkg-%d.whl", w, i, i)
				id := s.Begin("pypi", rawURL, prio, i%5 == 0, prio == PriorityInteractive)
				if id == "" {
					t.Error("empty task id")
					return
				}
				_, cancel := context.WithCancel(context.Background())
				s.BindCancel(id, cancel)
				if prio == PriorityInteractive {
					s.MarkPreparing(id)
				}
				s.MarkRunning(id)
				s.UpdateProgress(id, int64(i), 100)
				if i%2 == 0 {
					s.MarkHit(id)
				}
				s.MarkWaiting(id)
				_ = s.PrefetchMayRun(id)
				if _, ok := s.URLOf(id); !ok {
					t.Errorf("URLOf(%q) missing", id)
				}
				s.UnbindCancel(id)
				cancel()
				s.End(id, nil)
			}
		}(w)
	}
	// 同时高频读取任务列表与计数
	stop := make(chan struct{})
	var reader sync.WaitGroup
	for i := 0; i < 4; i++ {
		reader.Add(1)
		go func() {
			defer reader.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = s.List()
					_ = s.InteractiveActive()
					_ = s.ResumeCount()
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	reader.Wait()
}

func TestConcurrentCancelAndPurge(t *testing.T) {
	s, _ := newScheduler(t, schedCfg("pause", true))

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				rawURL := fmt.Sprintf("https://up.example/%d/%d.zip", w, i)
				id := s.Begin("npm", rawURL, PriorityPrefetch, false, false)
				s.MarkRunning(id)
				s.UpdateProgress(id, 1, 2)
				s.End(id, nil)
			}
		}(w)
	}
	var wg2 sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg2.Add(1)
		go func(i int) {
			defer wg2.Done()
			switch i % 5 {
			case 0:
				s.CancelMatching(Match{PrefetchOnly: true}, false)
			case 1:
				s.CancelAllActive(false)
			case 2:
				s.PurgePrefetch("npm")
			case 3:
				s.PurgeAll("npm")
			case 4:
				s.ClearFinished()
			}
		}(i)
	}
	wg2.Wait()
	close(stop)
	wg.Wait()
}

func TestConcurrentResumeTimerAndPause(t *testing.T) {
	s, reg := newScheduler(t, schedCfg("pause", true))

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := s.Begin("pypi", fmt.Sprintf("https://up.example/p%d", i), PriorityInteractive, false, true)
			s.MarkRunning(id)
			// 暂停/恢复同时发生
			if i%2 == 0 {
				id2 := s.Begin("pypi", fmt.Sprintf("https://up.example/q%d", i), PriorityPrefetch, false, false)
				s.MarkRunning(id2)
				s.End(id2, nil)
			}
			s.End(id, nil)
			_ = reg
		}(i)
	}
	wg.Wait()
	// 收尾不应留下活跃交互计数
	s.CancelAllActive(true)
	s.ResumePrefetchIfIdle()
	if got := s.InteractiveActive(); got != 0 {
		t.Fatalf("interactive active = %d, want 0", got)
	}
}

func BenchmarkBeginEnd(b *testing.B) {
	s := newBenchScheduler(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := s.Begin("pypi", "https://up.example/pkg.whl", PriorityInteractive, false, true)
		s.MarkRunning(id)
		s.End(id, nil)
	}
}

func BenchmarkBeginEndPrefetch(b *testing.B) {
	s := newBenchScheduler(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := s.Begin("pypi", "https://up.example/pkg.whl", PriorityPrefetch, false, false)
		s.MarkRunning(id)
		s.End(id, nil)
	}
}

func BenchmarkList1000(b *testing.B) {
	s := newBenchScheduler(b)
	for i := 0; i < 1000; i++ {
		id := s.Begin("pypi", fmt.Sprintf("https://up.example/%d.whl", i), PriorityInteractive, false, true)
		s.MarkRunning(id)
		s.UpdateProgress(id, int64(i), 1000)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(s.List()) != 1000 {
			b.Fatalf("tasks = %d", len(s.List()))
		}
	}
}
