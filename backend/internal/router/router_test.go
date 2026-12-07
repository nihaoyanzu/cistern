package router

import "testing"

// 策略值参与 X-Cistern-Strategy 响应头与前端展示，改动会破坏兼容性。
func TestStrategyValues(t *testing.T) {
	if StrategyProxy != "proxy" {
		t.Fatalf("StrategyProxy = %q", StrategyProxy)
	}
	if StrategyParallel != "parallel" {
		t.Fatalf("StrategyParallel = %q", StrategyParallel)
	}
}

func TestMatchZeroValue(t *testing.T) {
	var m Match
	if m.IsIndex || m.IsMetadata || m.ReadOnly || m.SmallFileBoost || m.SkipUpstreamHead {
		t.Fatalf("unexpected zero-value flags: %+v", m)
	}
	if m.Strategy != "" || m.TargetURL != "" || m.UpstreamBase != "" {
		t.Fatalf("unexpected zero-value fields: %+v", m)
	}
}
