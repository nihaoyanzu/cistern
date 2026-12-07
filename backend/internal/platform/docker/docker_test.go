package docker

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/router"
)

func routes() Routes {
	return Routes{
		Upstream:     "https://registry-1.docker.io",
		FileUpstream: "https://docker.m.daocloud.io",
	}
}

// blob 必须走 file 上游且不能 SkipUpstreamHead：
// containerd 会用 HEAD 的 Content-Length 校验 layer 完整性。
func TestMatchBlobUsesFileUpstream(t *testing.T) {
	const dig = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	m := MatchDocker("/v2/library/ubuntu/blobs/"+dig, routes())
	if m == nil {
		t.Fatal("blob not matched")
	}
	if m.Platform != "docker" || m.Strategy != router.StrategyParallel {
		t.Fatalf("match = %+v", m)
	}
	if m.SkipUpstreamHead {
		t.Fatal("blob path must not skip upstream HEAD")
	}
	if m.TargetURL != "https://docker.m.daocloud.io/v2/library/ubuntu/blobs/"+dig {
		t.Fatalf("target = %q", m.TargetURL)
	}
	if !m.ReadOnly {
		t.Fatal("expected read-only")
	}
}

func TestMatchManifestUsesRegistry(t *testing.T) {
	for _, p := range []string{
		"/v2/library/ubuntu/manifests/latest",
		"/v2/library/ubuntu/manifests/sha256:abc",
		"/v2/library/ubuntu/tags/list",
	} {
		m := MatchDocker(p, routes())
		if m == nil {
			t.Fatalf("%q not matched", p)
		}
		if m.Strategy != router.StrategyProxy || !m.IsIndex || !m.SmallFileBoost {
			t.Fatalf("%q flags = %+v", p, m)
		}
		if m.TargetURL != "https://registry-1.docker.io"+p {
			t.Fatalf("%q target = %q", p, m.TargetURL)
		}
	}
}

func TestMatchRejectsV2RootAndNonRegistry(t *testing.T) {
	for _, p := range []string{
		"/v2", "/v2/",
		"/", "/health",
		"/simple/pip/",
		"/react",
		"/Qwen/Qwen2/resolve/main/x.safetensors",
		"/github.com/pkg/errors/@v/v0.9.1.zip",
	} {
		if m := MatchDocker(p, routes()); m != nil {
			t.Errorf("%q should not be routed to docker: %+v", p, m)
		}
	}
}

func TestMatchRequiresUpstreams(t *testing.T) {
	const p = "/v2/library/ubuntu/manifests/latest"
	if MatchDocker(p, Routes{}) != nil {
		t.Fatal("empty upstream routed")
	}
	if MatchDocker(p, Routes{FileUpstream: "https://b"}) != nil {
		t.Fatal("missing registry upstream routed")
	}
}
