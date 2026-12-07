package huggingface

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/router"
)

func routes() Routes {
	return Routes{
		Upstream:     "https://huggingface.co",
		FileUpstream: "https://hf-mirror.com",
	}
}

// 文件下载必须走 file 上游且不能 SkipUpstreamHead：
// huggingface_hub 依赖 Content-Length / X-Linked-Etag 做校验。
func TestMatchResolveFileUsesFileUpstream(t *testing.T) {
	const p = "/Qwen/Qwen2-7B/resolve/main/model-00001-of-00002.safetensors"
	m := MatchHuggingFace(p, routes())
	if m == nil {
		t.Fatal("resolve path not matched")
	}
	if m.Platform != "huggingface" || m.Strategy != router.StrategyParallel {
		t.Fatalf("match = %+v", m)
	}
	if m.SkipUpstreamHead {
		t.Fatal("huggingface file path must probe upstream HEAD")
	}
	if m.TargetURL != "https://hf-mirror.com"+p {
		t.Fatalf("target = %q", m.TargetURL)
	}
	if !m.ReadOnly {
		t.Fatal("expected read-only match")
	}
}

func TestMatchAPIPathsUseMetaUpstream(t *testing.T) {
	for _, p := range []string{
		"/api/models/Qwen/Qwen2-7B",
		"/api/datasets/squad",
		"/api/models",
		"/api/resolve-cache/models/Qwen/Qwen2-7B/abc",
	} {
		m := MatchHuggingFace(p, routes())
		if m == nil {
			t.Fatalf("%q not matched", p)
		}
		if m.Strategy != router.StrategyProxy || !m.IsIndex || !m.SmallFileBoost {
			t.Fatalf("%q flags = %+v", p, m)
		}
		if m.TargetURL != "https://huggingface.co"+p {
			t.Fatalf("%q target = %q", p, m.TargetURL)
		}
	}
}

func TestMatchRejectsSpacesAndOtherPlatforms(t *testing.T) {
	for _, p := range []string{
		"/",
		"/spaces/foo/bar/resolve/main/app.py",
		"/simple/pip/",
		"/react",
		"/v2/library/ubuntu/manifests/latest",
		"/github.com/pkg/errors/@v/v0.9.1.zip",
		"/maven2/org/x/y/1/y-1.jar",
	} {
		if m := MatchHuggingFace(p, routes()); m != nil {
			t.Errorf("%q should not be routed to huggingface: %+v", p, m)
		}
	}
}

func TestMatchRequiresUpstreams(t *testing.T) {
	const p = "/Qwen/Qwen2/resolve/main/x.safetensors"
	if MatchHuggingFace(p, Routes{}) != nil {
		t.Fatal("empty upstream routed")
	}
	if MatchHuggingFace(p, Routes{FileUpstream: "https://b"}) != nil {
		t.Fatal("missing meta upstream routed")
	}
}
