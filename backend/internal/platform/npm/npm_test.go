package npm

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/router"
)

func routes() Routes {
	return Routes{
		Upstream:     "https://registry.npmjs.org",
		FileUpstream: "https://registry.npmmirror.com",
	}
}

// tarball 走 file 上游 + 并行分片 + 跳过 HEAD（npm 没有可靠的 Content-Length 保证，
// HEAD 反而会拖慢首字节）。
func TestMatchTarballUsesFileUpstream(t *testing.T) {
	m := MatchNPM("/react/-/react-18.2.0.tgz", routes())
	if m == nil {
		t.Fatal("tarball not matched")
	}
	if m.Platform != "npm" || m.Strategy != router.StrategyParallel {
		t.Fatalf("match = %+v", m)
	}
	if m.TargetURL != "https://registry.npmmirror.com/react/-/react-18.2.0.tgz" {
		t.Fatalf("target = %q", m.TargetURL)
	}
	if !m.ReadOnly || !m.SkipUpstreamHead || m.IsIndex {
		t.Fatalf("flags = %+v", m)
	}

	scoped := MatchNPM("/@types/node/-/node-20.11.0.tgz", routes())
	if scoped == nil || scoped.TargetURL != "https://registry.npmmirror.com/@types/node/-/node-20.11.0.tgz" {
		t.Fatalf("scoped tarball = %+v", scoped)
	}
}

func TestMatchPackumentUsesMetaUpstream(t *testing.T) {
	for _, p := range []string{"/react", "/@types/node", "/react/18.2.0", "react"} {
		m := MatchNPM(p, routes())
		if m == nil {
			t.Fatalf("%q not matched", p)
		}
		if m.Strategy != router.StrategyProxy || !m.IsIndex || !m.SmallFileBoost || !m.ReadOnly {
			t.Fatalf("%q flags = %+v", p, m)
		}
		want := "https://registry.npmjs.org" + p
		if p == "react" {
			want = "https://registry.npmjs.org/react"
		}
		if m.TargetURL != want {
			t.Fatalf("%q target = %q, want %q", p, m.TargetURL, want)
		}
	}
}

// 各平台同名路径必须让位，否则 npm 会把 Go / HF / Maven / Docker 请求抢走。
func TestMatchReservedPathsReturnNil(t *testing.T) {
	for _, p := range []string{
		"/", "/health",
		"/simple/pip/",
		"/packages/ab/cd/pip-1.0.whl",
		"/api/models/Qwen/Qwen2",
		"/v2/library/ubuntu/manifests/latest",
		"/v2",
		"/github.com/pkg/errors/@v/v0.9.1.zip",
		"/github.com/pkg/errors/@latest",
		"/sumdb/sum.golang.org/supported",
		"/Qwen/Qwen2/resolve/main/model.safetensors",
		"/api/datasets/x",
		"/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar",
		"/org/apache/commons/commons-lang3/maven-metadata.xml",
	} {
		if m := MatchNPM(p, routes()); m != nil {
			t.Errorf("%q should not be routed to npm: %+v", p, m)
		}
	}
}

func TestMatchRequiresUpstreams(t *testing.T) {
	if MatchNPM("/react", Routes{}) != nil {
		t.Fatal("empty upstream routed")
	}
	if MatchNPM("/react", Routes{Upstream: "https://a"}) != nil {
		t.Fatal("missing file upstream routed")
	}
	if MatchNPM("/react", Routes{FileUpstream: "https://b"}) != nil {
		t.Fatal("missing meta upstream routed")
	}
}

func TestMatchTrimsTrailingSlashes(t *testing.T) {
	m := MatchNPM("/react", Routes{Upstream: " https://a/ ", FileUpstream: "https://b/"})
	if m == nil || m.TargetURL != "https://a/react" || m.UpstreamBase != "https://a" {
		t.Fatalf("match = %+v", m)
	}
}
