package pypi

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/router"
)

func testCfg() config.PlatformConfig {
	return config.NormalizePlatform("pypi", config.PlatformConfig{
		Upstream:         "https://pypi.tuna.tsinghua.edu.cn/simple",
		FileUpstream:     "https://pypi.tuna.tsinghua.edu.cn",
		MetadataUpstream: "https://pypi.tuna.tsinghua.edu.cn",
	})
}

func TestMatchSimpleIndex(t *testing.T) {
	for _, p := range []string{"/simple", "/simple/", "/simple/pip/", "/simple/requests/"} {
		m := MatchPyPI(p, Routes{
			Upstream:     testCfg().Upstream,
			FileUpstream: testCfg().FileUpstream,
		})
		if m == nil {
			t.Fatalf("%q not matched", p)
		}
		if m.Strategy != router.StrategyProxy || !m.IsIndex || !m.SmallFileBoost {
			t.Fatalf("%q flags = %+v", p, m)
		}
		want := "https://pypi.tuna.tsinghua.edu.cn/simple" + p[len("/simple"):]
		if m.TargetURL != want {
			t.Fatalf("%q target = %q, want %q", p, m.TargetURL, want)
		}
	}
}

func TestMatchPackageArtifact(t *testing.T) {
	m := MatchPyPI("/packages/ab/cd/pip-24.0-py3-none-any.whl", Routes{
		Upstream:     testCfg().Upstream,
		FileUpstream: testCfg().FileUpstream,
	})
	if m == nil {
		t.Fatal("artifact not matched")
	}
	if m.Strategy != router.StrategyParallel || m.IsIndex || m.IsMetadata {
		t.Fatalf("artifact match = %+v", m)
	}
	if m.TargetURL != "https://pypi.tuna.tsinghua.edu.cn/packages/ab/cd/pip-24.0-py3-none-any.whl" {
		t.Fatalf("target = %q", m.TargetURL)
	}
}

func TestMatchMetadataArtifact(t *testing.T) {
	m := MatchPyPI("/packages/ab/cd/pip-24.0-py3-none-any.whl.metadata", Routes{
		Upstream:         testCfg().Upstream,
		FileUpstream:     testCfg().FileUpstream,
		MetadataUpstream: testCfg().MetadataUpstream,
	})
	if m == nil {
		t.Fatal("metadata not matched")
	}
	if !m.IsMetadata || m.Strategy != router.StrategyProxy {
		t.Fatalf("metadata match = %+v", m)
	}
	if m.TargetURL != "https://pypi.tuna.tsinghua.edu.cn/packages/ab/cd/pip-24.0-py3-none-any.whl.metadata" {
		t.Fatalf("metadata target = %q", m.TargetURL)
	}

	// 缺 metadata 上游时退回不代理（避免把 PEP 658 请求打到文件源）
	if got := MatchPyPI("/packages/ab/cd/pip-24.0-py3-none-any.whl.metadata", Routes{
		Upstream:     testCfg().Upstream,
		FileUpstream: testCfg().FileUpstream,
	}); got != nil {
		t.Fatalf("metadata without metadata upstream = %+v", got)
	}
}

// 裸 /packages 与目录页会命中上游 HTML 浏览页，必须拒绝。
func TestMatchRejectsNonArtifactPackages(t *testing.T) {
	for _, p := range []string{
		"/packages",
		"/packages/",
		"/packages/ab/cd/",
		"/packages/index.html",
	} {
		if m := MatchPyPI(p, Routes{
			Upstream:     testCfg().Upstream,
			FileUpstream: testCfg().FileUpstream,
		}); m != nil {
			t.Errorf("%q should not be proxied: %+v", p, m)
		}
	}
}

func TestMatchRejectsOtherPlatforms(t *testing.T) {
	for _, p := range []string{
		"/", "/health", "/react", "/v2/library/ubuntu/manifests/latest",
		"/github.com/pkg/errors/@v/v0.9.1.zip",
		"/Qwen/Qwen2/resolve/main/x.safetensors",
		"/index.json",
	} {
		if m := MatchPyPI(p, Routes{Upstream: testCfg().Upstream, FileUpstream: testCfg().FileUpstream}); m != nil {
			t.Errorf("%q should not be routed to pypi: %+v", p, m)
		}
	}
}

func TestMatchRequiresUpstreams(t *testing.T) {
	for _, r := range []Routes{
		{},
		{Upstream: "https://a"}, // 缺 file upstream
		{FileUpstream: "https://b"},
	} {
		if MatchPyPI("/simple/pip/", r) != nil {
			t.Fatalf("incomplete routes matched: %+v", r)
		}
	}
}
