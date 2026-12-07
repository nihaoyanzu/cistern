package prefetch

import (
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestRestorePendingPrefetch(t *testing.T) {
	cfg, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer cfg.Close()
	s := &Service{cfg: cfg, active: map[string]waitingItem{}}
	s.manual = []manualItem{{Spec: "demo==1.0", Platform: "pypi"}}
	s.delayed = []delayedItem{{url: "https://example.test/a.whl", platform: "pypi", attempt: 1, after: time.Now().Add(time.Minute)}}
	s.active["https://example.test/b.whl"] = waitingItem{url: "https://example.test/b.whl", platform: "pypi"}
	s.mu.Lock()
	s.savePendingLocked()
	s.mu.Unlock()
	restored := &Service{cfg: cfg, active: map[string]waitingItem{}}
	restored.restorePending()
	if len(restored.manual) != 1 || len(restored.delayed) != 1 || len(restored.waiting) != 1 || restored.waiting[0].url != "https://example.test/b.whl" {
		t.Fatalf("restored queue: manual=%v delayed=%v waiting=%v", restored.manual, restored.delayed, restored.waiting)
	}
}
