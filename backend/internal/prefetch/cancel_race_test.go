package prefetch

import (
	"context"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestCancelledQueueItemCannotRequeueOrStart(t *testing.T) {
	s := &Service{activeRun: map[string]uint64{}, platformEpoch: map[string]uint64{}}
	const rawURL = "https://example.test/a.whl"
	s.mu.Lock()
	token := s.tokenLocked(rawURL, "pypi")
	s.mu.Unlock()
	s.invalidateMatching("pypi")
	s.enqueueWaiting(rawURL, "pypi", 0, token)
	s.enqueueDelayed(rawURL, "pypi", 1, token)
	s.startOneAttempt(context.Background(), rawURL, "pypi", 0, token)
	if len(s.waiting) != 0 || len(s.delayed) != 0 || len(s.activeRun) != 0 {
		t.Fatalf("cancelled work returned to queue: waiting=%v delayed=%v active=%v", s.waiting, s.delayed, s.activeRun)
	}
}

func TestOldWorkerCannotRemoveNewWorker(t *testing.T) {
	cfg, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer cfg.Close()
	const rawURL = "https://example.test/a.whl"
	_, newCancel := context.WithCancel(context.Background())
	defer newCancel()
	s := &Service{
		cfg:       cfg,
		cancel:    map[string]context.CancelFunc{rawURL: newCancel},
		active:    map[string]waitingItem{rawURL: {url: rawURL, platform: "pypi"}},
		activeRun: map[string]uint64{rawURL: 2},
	}
	s.finishRun(rawURL, 1)
	if s.cancel[rawURL] == nil || s.activeRun[rawURL] != 2 || s.active[rawURL].url != rawURL {
		t.Fatal("old worker removed the replacement worker")
	}
	s.finishRun(rawURL, 2)
	if len(s.cancel) != 0 || len(s.activeRun) != 0 || len(s.active) != 0 {
		t.Fatal("current worker was not cleaned up")
	}
}

func TestShutdownKeepsQueuedWorkUntilRestartFails(t *testing.T) {
	cfg, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer cfg.Close()
	s := &Service{cfg: cfg, root: context.Background(), platformEpoch: map[string]uint64{}, activeRun: map[string]uint64{}}
	s.manual = []manualItem{{Spec: "demo==1.0", Platform: "pypi"}}
	s.delayed = []delayedItem{{url: "https://example.test/a.whl", platform: "pypi"}}
	s.waiting = []waitingItem{{url: "https://example.test/b.whl", platform: "pypi"}}
	s.transit = map[uint64]waitingItem{1: {url: "https://example.test/c.whl", platform: "pypi"}}
	if err := s.PrepareShutdown(); err != nil {
		t.Fatal(err)
	}
	s.drainManual(context.Background())
	s.drainDelayed(context.Background())
	s.drainWaiting(context.Background())
	if len(s.manual) != 1 || len(s.delayed) != 1 || len(s.waiting) != 1 {
		t.Fatal("shutdown discarded pending work")
	}
	var saved pendingState
	if ok, err := cfg.Store().GetJSON(context.Background(), pendingStateKey, &saved); err != nil || !ok {
		t.Fatalf("pending work was not persisted: %v", err)
	}
	if len(saved.Manual) != 1 || len(saved.Delayed) != 1 || len(saved.Waiting) != 1 || len(saved.Transit) != 1 {
		t.Fatalf("incomplete pending state: %+v", saved)
	}
}

func TestClearPrefetchInvalidatesInTransitItem(t *testing.T) {
	cfg, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer cfg.Close()
	s := &Service{cfg: cfg, activeRun: map[string]uint64{}, platformEpoch: map[string]uint64{}}
	s.manual = []manualItem{{Spec: "demo==1.0", Platform: "pypi"}, {Spec: "other", Platform: "npm"}}
	s.transit = map[uint64]waitingItem{
		1: {url: "https://example.test/a.whl", platform: "pypi"},
		2: {url: "https://example.test/b.tgz", platform: "npm"},
	}
	s.mu.Lock()
	stale := s.tokenLocked("https://example.test/a.whl", "pypi")
	s.mu.Unlock()
	s.clearPrefetchMatching("pypi")
	if len(s.manual) != 1 || s.manual[0].Platform != "npm" || len(s.transit) != 1 || s.transit[2].platform != "npm" {
		t.Fatalf("platform clear removed wrong work: manual=%v transit=%v", s.manual, s.transit)
	}
	s.startOneAttempt(context.Background(), "https://example.test/a.whl", "pypi", 0, stale)
	if len(s.activeRun) != 0 {
		t.Fatal("cancelled in-transit work started")
	}
}
