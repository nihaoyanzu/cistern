package config

import "testing"

func TestCloneConfigDoesNotShareMutableFields(t *testing.T) {
	original := Config{
		Platforms: map[string]PlatformConfig{"pypi": {Upstream: "old"}},
		RateLimit: RateLimitConfig{Windows: []RateLimitWindow{{Start: "09:00"}}},
		Scheduler: SchedulerConfig{Prefetch: PrefetchConfig{TargetPython: []string{"3.11"}}},
	}
	copy := cloneConfig(original)
	copy.Platforms["pypi"] = PlatformConfig{Upstream: "new"}
	copy.RateLimit.Windows[0].Start = "10:00"
	copy.Scheduler.Prefetch.TargetPython[0] = "3.12"
	if original.Platforms["pypi"].Upstream != "old" || original.RateLimit.Windows[0].Start != "09:00" || original.Scheduler.Prefetch.TargetPython[0] != "3.11" {
		t.Fatal("config snapshot shares mutable state")
	}
}

func TestFailedConfigUpdateKeepsPreviousSnapshot(t *testing.T) {
	m, err := Open(Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	previous := m.Get().Server.UpstreamProxy
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.Update(func(cfg *Config) { cfg.Server.UpstreamProxy = "http://new-proxy.test" }); err == nil {
		t.Fatal("expected persistence failure")
	}
	if got := m.Get().Server.UpstreamProxy; got != previous {
		t.Fatalf("failed update changed live config to %q", got)
	}
}
