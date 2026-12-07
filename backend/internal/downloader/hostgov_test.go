package downloader

import (
	"sync"
	"testing"
)

func TestHostKey(t *testing.T) {
	cases := map[string]string{
		"https://mirror.test/path?q=1": "mirror.test",
		"http://mirror.test:8080/":     "mirror.test:8080",
		"not a url":                    "not a url",
		"":                             "",
	}
	for in, want := range cases {
		if got := hostKey(in); got != want {
			t.Fatalf("hostKey(%q) = %q want %q", in, got, want)
		}
	}
}

func TestHostGovernorLimit(t *testing.T) {
	var nilGov *HostGovernor
	if got := nilGov.Limit("h", 3); got != 3 {
		t.Fatalf("nil gov limit = %d", got)
	}
	if got := nilGov.Limit("h", 0); got != 1 {
		t.Fatalf("nil gov default = %d", got)
	}

	g := newHostGovernor()
	if got := g.Limit("h", 0); got != 1 {
		t.Fatalf("initial limit = %d", got)
	}
	if got := g.Limit("h", 2); got != 1 {
		t.Fatalf("ceiling 2 initial = %d", got)
	}
	// 8 次成功必须爬升一档。
	for i := 0; i < govClimbSuccess; i++ {
		g.ObserveSuccess("h")
	}
	if got := g.EffectiveForTest("h"); got != 2 {
		t.Fatalf("after climb = %d", got)
	}
	// ceiling=2 后继续成功不应越界。
	for i := 0; i < govClimbSuccess*3; i++ {
		g.ObserveSuccess("h")
	}
	if got, lim := g.EffectiveForTest("h"), g.Limit("h", 2); got != 2 || lim != 2 {
		t.Fatalf("effective=%d limit=%d", got, lim)
	}
	if got := g.Limit("h", 1); got != 1 {
		t.Fatalf("shrink ceiling = %d", got)
	}
}

func TestHostGovernorRateLimitHalvesAndBlocksClimb(t *testing.T) {
	g := newHostGovernor()
	for i := 0; i < govClimbSuccess*4; i++ {
		g.ObserveSuccess("h")
	}
	before := g.EffectiveForTest("h")
	if before < 2 {
		t.Fatalf("precondition effective = %d", before)
	}
	g.ObserveRateLimit("h")
	after := g.EffectiveForTest("h")
	if after >= before || after < 1 {
		t.Fatalf("after rate limit = %d (before %d)", after, before)
	}
	// 承压窗口内成功不得爬升。
	for i := 0; i < govClimbSuccess*4; i++ {
		g.ObserveSuccess("h")
	}
	if got := g.EffectiveForTest("h"); got != after {
		t.Fatalf("climbed during pressure: %d → %d", after, got)
	}
}

func TestHostGovernorStallDenseHalves(t *testing.T) {
	g := newHostGovernor()
	for i := 0; i < govClimbSuccess*4; i++ {
		g.ObserveSuccess("h")
	}
	before := g.EffectiveForTest("h")
	g.ObserveStall("h")
	if got := g.EffectiveForTest("h"); got != before {
		t.Fatalf("single stall changed effective %d → %d", before, got)
	}
	g.ObserveStall("h")
	after := g.EffectiveForTest("h")
	if after >= before || after < 1 {
		t.Fatalf("dense stall effective = %d (before %d)", after, before)
	}
	// dense 触发后窗口被清空：再一次 stall 不应继续减半。
	g.ObserveStall("h")
	if got := g.EffectiveForTest("h"); got != after {
		t.Fatalf("stall window not reset: %d → %d", after, got)
	}
}

func TestHostGovernorPrefetchSlots(t *testing.T) {
	var nilGov *HostGovernor
	if !nilGov.TryBeginPrefetch("h") {
		t.Fatal("nil gov must allow prefetch")
	}
	nilGov.EndPrefetch("h") // 不应 panic

	g := newHostGovernor()
	limit := g.FileEffectiveForTest("h")
	if limit != govFileInitial {
		t.Fatalf("file effective = %d", limit)
	}
	for i := 0; i < limit; i++ {
		if !g.TryBeginPrefetch("h") {
			t.Fatalf("slot %d should be free", i)
		}
	}
	if g.TryBeginPrefetch("h") {
		t.Fatal("prefetch slots should be exhausted")
	}
	g.EndPrefetch("h")
	if !g.TryBeginPrefetch("h") {
		t.Fatal("slot should be reusable")
	}
	g.EndPrefetch("h")
	g.EndPrefetch("h") // 多余释放不应变成负数
	if g.state("h").inflightPrefetch != 0 {
		t.Fatalf("inflight = %d", g.state("h").inflightPrefetch)
	}
}

func TestHostGovernorFileClimb(t *testing.T) {
	g := newHostGovernor()
	start := g.FileEffectiveForTest("h")
	for i := 0; i < govFileClimbSuccess; i++ {
		g.ObserveSuccess("h")
	}
	if got := g.FileEffectiveForTest("h"); got != start+1 {
		t.Fatalf("file effective = %d want %d", got, start+1)
	}
	g.ObserveRateLimit("h")
	if got := g.FileEffectiveForTest("h"); got != 1 {
		t.Fatalf("after rate limit file effective = %d", got)
	}
}

func TestHostGovernorConcurrent(t *testing.T) {
	g := newHostGovernor()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			hosts := []string{"a", "b", ""}
			h := hosts[i%len(hosts)]
			for j := 0; j < 100; j++ {
				switch j % 6 {
				case 0:
					_ = g.Limit(h, 8)
				case 1:
					g.ObserveSuccess(h)
				case 2:
					g.ObserveRateLimit(h)
				case 3:
					g.ObserveStall(h)
				case 4:
					if g.TryBeginPrefetch(h) {
						g.EndPrefetch(h)
					}
				case 5:
					_ = g.EffectiveForTest(h)
					_ = g.FileEffectiveForTest(h)
				}
			}
		}(i)
	}
	wg.Wait()
	if got := g.EffectiveForTest("a"); got < 1 {
		t.Fatalf("effective = %d", got)
	}
}
