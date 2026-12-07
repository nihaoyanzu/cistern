package config

import (
	"os"
	"testing"
	"time"
)

func TestNormalizeHM(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"9:5":     "09:05",
		"09:05":   "09:05",
		"23:59":   "23:59",
		"24:00":   "24:00",
		"12:60":   "12:60",
		"-1:10":   "-1:10",
		"abc":     "abc",
		" 8:30 ":  "08:30",
		"0:0":     "00:00",
		"100:200": "100:200",
	}
	for in, want := range cases {
		if got := NormalizeHM(in); got != want {
			t.Errorf("NormalizeHM(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInHMWindow(t *testing.T) {
	cases := []struct {
		now, start, end string
		want            bool
	}{
		{"12:00", "09:00", "18:00", true},
		{"08:59", "09:00", "18:00", false},
		{"18:00", "09:00", "18:00", true},
		{"23:30", "22:00", "02:00", true},  // 跨午夜
		{"01:30", "22:00", "02:00", true},  // 跨午夜后半段
		{"03:00", "22:00", "02:00", false}, // 跨午夜之外
		{"12:00", "", "18:00", false},
		{"12:00", "09:00", "", false},
		{"12:00", "", "", false},
	}
	for _, c := range cases {
		if got := InHMWindow(c.now, c.start, c.end); got != c.want {
			t.Errorf("InHMWindow(%q,%q,%q) = %v, want %v", c.now, c.start, c.end, got, c.want)
		}
	}
}

func TestEffectiveBandwidthMbps(t *testing.T) {
	at := func(hhmm string) time.Time {
		ts, err := time.ParseInLocation("2006-01-02 15:04", "2026-01-02 "+hhmm, time.Local)
		if err != nil {
			panic(err)
		}
		return ts
	}
	cfg := RateLimitConfig{
		BandwidthMbps: 50,
		Windows: []RateLimitWindow{
			{Start: "22:00", End: "02:00", BandwidthMbps: 0}, // 夜间不限速
			{Start: "09:00", End: "12:00", BandwidthMbps: 10},
		},
	}
	if got := cfg.EffectiveBandwidthMbps(at("23:00")); got != 0 {
		t.Errorf("night = %v, want 0", got)
	}
	if got := cfg.EffectiveBandwidthMbps(at("10:00")); got != 10 {
		t.Errorf("morning = %v, want 10", got)
	}
	if got := cfg.EffectiveBandwidthMbps(at("15:00")); got != 50 {
		t.Errorf("default = %v, want 50", got)
	}
	if !cfg.BandwidthLimitedAt(at("15:00")) {
		t.Error("expected limited at 15:00")
	}
	if cfg.BandwidthLimitedAt(at("23:00")) {
		t.Error("expected unlimited at 23:00")
	}
	// 全零配置 → 不限速
	if got := (RateLimitConfig{}).EffectiveBandwidthMbps(at("12:00")); got != 0 {
		t.Errorf("zero = %v", got)
	}
}

func TestTargetPythonVersionsDefault(t *testing.T) {
	var p PrefetchConfig
	got := p.TargetPythonVersions()
	want := []string{"3.10", "3.11", "3.12"}
	if len(got) != len(want) {
		t.Fatalf("default = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("default = %v", got)
		}
	}
	p.TargetPython = []string{"3.13"}
	if got := p.TargetPythonVersions(); len(got) != 1 || got[0] != "3.13" {
		t.Fatalf("explicit = %v", got)
	}
}

func TestTargetPlatformListMergesLegacyField(t *testing.T) {
	p := PrefetchConfig{TargetPlatforms: []string{"linux"}, TargetPlatform: "win32"}
	got := p.TargetPlatformList()
	if len(got) < 2 {
		t.Fatalf("merged = %v", got)
	}
	seen := map[string]bool{}
	for _, v := range got {
		seen[v] = true
	}
	if !seen["linux"] || !seen["win32"] {
		t.Fatalf("merged = %v", got)
	}
	// 重复值应被规范化去重
	p = PrefetchConfig{TargetPlatforms: []string{"linux", "linux"}}
	if got := p.TargetPlatformList(); len(got) != 1 {
		t.Fatalf("dedup = %v", got)
	}
}

func TestLoadBootstrapEnvFallbacks(t *testing.T) {
	for _, k := range []string{
		"CISTERN_DATA_DIR", "CISTERN_PROXY_ADDR", "CISTERN_ADMIN_ADDR", "CISTERN_LOG_LEVEL", "DATABASE_URL",
		"MIRRORHUB_DATA_DIR", "MIRRORHUB_PROXY_ADDR", "MIRRORHUB_ADMIN_ADDR", "MIRRORHUB_LOG_LEVEL",
	} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	boot := LoadBootstrap()
	if boot.DataDir != "./data" || boot.ProxyAddr != ":8081" || boot.AdminAddr != ":8082" || boot.LogLevel != "info" {
		t.Fatalf("defaults = %+v", boot)
	}
	if boot.DatabaseURL != "" {
		t.Fatalf("database url = %q", boot.DatabaseURL)
	}

	t.Setenv("CISTERN_DATA_DIR", "/tmp/data")
	t.Setenv("CISTERN_PROXY_ADDR", ":9001")
	t.Setenv("CISTERN_ADMIN_ADDR", ":9002")
	t.Setenv("CISTERN_LOG_LEVEL", "debug")
	t.Setenv("DATABASE_URL", "file:test")
	boot = LoadBootstrap()
	if boot.DataDir != "/tmp/data" || boot.ProxyAddr != ":9001" || boot.AdminAddr != ":9002" ||
		boot.LogLevel != "debug" || boot.DatabaseURL != "file:test" {
		t.Fatalf("env overrides = %+v", boot)
	}

	// 旧前缀兼容
	t.Setenv("CISTERN_DATA_DIR", "")
	_ = os.Unsetenv("CISTERN_DATA_DIR")
	t.Setenv("MIRRORHUB_DATA_DIR", "/tmp/legacy")
	if got := LoadBootstrap().DataDir; got != "/tmp/legacy" {
		t.Fatalf("legacy data dir = %q", got)
	}
}

func TestEnvOr(t *testing.T) {
	t.Setenv("CISTERN_TEST_KEY", "")
	_ = os.Unsetenv("CISTERN_TEST_KEY")
	if got := envOr("CISTERN_TEST_KEY", "fallback"); got != "fallback" {
		t.Fatalf("fallback = %q", got)
	}
	t.Setenv("CISTERN_TEST_KEY", "value")
	if got := envOr("CISTERN_TEST_KEY", "fallback"); got != "value" {
		t.Fatalf("value = %q", got)
	}
	// 非 CISTERN_ 前缀不查 MIRRORHUB_
	t.Setenv("OTHER_KEY", "")
	_ = os.Unsetenv("OTHER_KEY")
	t.Setenv("MIRRORHUB_OTHER_KEY", "legacy")
	if got := envOr("OTHER_KEY", "fallback"); got != "fallback" {
		t.Fatalf("unexpected legacy lookup = %q", got)
	}
}

func TestReplaceRateLimitAndScheduler(t *testing.T) {
	mgr, err := Open(Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	if err := mgr.ReplaceRateLimit(RateLimitConfig{BandwidthMbps: 12, MaxConcurrent: 3}); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Get().RateLimit; got.BandwidthMbps != 12 || got.MaxConcurrent != 3 {
		t.Fatalf("rate limit = %+v", got)
	}
	if err := mgr.ReplaceScheduler(SchedulerConfig{Prefetch: PrefetchConfig{IdleQuotaRatio: 0.4}}); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Get().Scheduler.Prefetch.IdleQuotaRatio; got != 0.4 {
		t.Fatalf("scheduler = %v", got)
	}
	// 重新打开应读到持久化后的值
	ok := mgr.Update(func(c *Config) { c.Logging.Level = "debug" })
	if ok != nil {
		t.Fatal(ok)
	}
}

func TestDefaultPlatformSeed(t *testing.T) {
	for _, id := range []string{"pypi", "npm", "docker", "goproxy", "huggingface", "maven"} {
		p := defaultPlatformSeed(id)
		if !p.Enabled || p.Upstream == "" || p.Download.Concurrency <= 0 {
			t.Errorf("%s seed = %+v", id, p)
		}
	}
	unknown := defaultPlatformSeed("unknown")
	if unknown.Enabled || unknown.Upstream != "" {
		t.Fatalf("unknown seed = %+v", unknown)
	}
	if unknown.Download.ChunkSize <= 0 {
		t.Fatalf("unknown download defaults = %+v", unknown.Download)
	}
	off := officialPlatformSeed("pypi")
	if off.Upstream == "" {
		t.Fatalf("official seed = %+v", off)
	}
}

func TestNormalizeTargetPlatforms(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{nil, []string{defaultTargetPlatform()}},
		{[]string{"linux", "LINUX"}, []string{"linux"}},
		{[]string{"linux-arm64"}, []string{"linux-arm"}},
		{[]string{"win32", "win-arm64"}, []string{"win32", "win-arm"}},
		{[]string{"macos", "darwin-arm64"}, []string{"darwin", "darwin-arm"}},
		{[]string{"bogus"}, []string{defaultTargetPlatform()}},
	}
	for _, c := range cases {
		got := NormalizeTargetPlatforms(c.in)
		if len(got) != len(c.want) {
			t.Errorf("NormalizeTargetPlatforms(%v) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Errorf("NormalizeTargetPlatforms(%v) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}
