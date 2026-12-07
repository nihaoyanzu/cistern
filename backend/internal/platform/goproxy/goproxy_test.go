package goproxy

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/router"
)

func routes() Routes {
	return Routes{
		Upstream:     "https://proxy.golang.org",
		FileUpstream: "https://goproxy.cn",
		SumUpstream:  "https://sum.golang.org",
	}
}

// .zip/.mod 是真正的大制品：走 file 上游 + 分片并行 + 跳过 HEAD。
func TestMatchModuleFilesUseFileUpstream(t *testing.T) {
	for _, p := range []string{
		"/github.com/pkg/errors/@v/v0.9.1.zip",
		"/github.com/pkg/errors/@v/v0.9.1.mod",
	} {
		m := MatchGoproxy(p, routes())
		if m == nil {
			t.Fatalf("%q not matched", p)
		}
		if m.Platform != "goproxy" || m.Strategy != router.StrategyParallel {
			t.Fatalf("%q match = %+v", p, m)
		}
		if !m.SkipUpstreamHead || !m.ReadOnly || m.IsIndex {
			t.Fatalf("%q flags = %+v", p, m)
		}
		if m.TargetURL != "https://goproxy.cn"+p {
			t.Fatalf("%q target = %q", p, m.TargetURL)
		}
	}
}

func TestMatchModuleMetadataUsesMetaUpstream(t *testing.T) {
	for _, p := range []string{
		"/github.com/pkg/errors/@v/list",
		"/github.com/pkg/errors/@v/v0.9.1.info",
		"/github.com/pkg/errors/@latest",
	} {
		m := MatchGoproxy(p, routes())
		if m == nil {
			t.Fatalf("%q not matched", p)
		}
		if m.Strategy != router.StrategyProxy || !m.IsIndex || !m.SmallFileBoost {
			t.Fatalf("%q flags = %+v", p, m)
		}
		if m.TargetURL != "https://proxy.golang.org"+p {
			t.Fatalf("%q target = %q", p, m.TargetURL)
		}
	}
}

// sumdb：/supported 由本地探针响应，不能打到上游；
// lookup/tile 走 sum 上游且需按 sum.golang.org 的裸路径改写。
func TestMatchSumDB(t *testing.T) {
	if m := MatchGoproxy("/sumdb/sum.golang.org/supported", routes()); m != nil {
		t.Fatalf("sumdb supported should be local: %+v", m)
	}

	m := MatchGoproxy("/sumdb/sum.golang.org/lookup/github.com/pkg/errors@v0.9.1", routes())
	if m == nil {
		t.Fatal("sumdb lookup not matched")
	}
	if m.Strategy != router.StrategyProxy || !m.IsIndex {
		t.Fatalf("sumdb match = %+v", m)
	}
	if m.TargetURL != "https://sum.golang.org/lookup/github.com/pkg/errors@v0.9.1" {
		t.Fatalf("sumdb target = %q", m.TargetURL)
	}

	// goproxy.cn 风格：sum 上游就是代理本身，路径原样拼接
	cn := routes()
	cn.SumUpstream = "https://goproxy.cn"
	m = MatchGoproxy("/sumdb/sum.golang.org/lookup/x@v1", cn)
	if m == nil || m.TargetURL != "https://goproxy.cn/sumdb/sum.golang.org/lookup/x@v1" {
		t.Fatalf("cn sumdb = %+v", m)
	}

	// 缺 sum 上游时不能拼出相对 URL
	noSum := routes()
	noSum.SumUpstream = ""
	if m := MatchGoproxy("/sumdb/sum.golang.org/lookup/x@v1", noSum); m != nil {
		t.Fatalf("sumdb routed without upstream: %+v", m)
	}
}

func TestMatchRejectsNonGoPaths(t *testing.T) {
	for _, p := range []string{
		"/", "/health",
		"/simple/pip/",
		"/react",
		"/v2/library/ubuntu/manifests/latest",
		"/Qwen/Qwen2/resolve/main/x.safetensors",
	} {
		if m := MatchGoproxy(p, routes()); m != nil {
			t.Errorf("%q should not be routed to goproxy: %+v", p, m)
		}
	}
}

func TestMatchRequiresUpstreams(t *testing.T) {
	const p = "/github.com/pkg/errors/@v/v0.9.1.zip"
	if MatchGoproxy(p, Routes{}) != nil {
		t.Fatal("empty upstream routed")
	}
	if MatchGoproxy(p, Routes{Upstream: "https://a"}) != nil {
		t.Fatal("missing file upstream routed")
	}
}
