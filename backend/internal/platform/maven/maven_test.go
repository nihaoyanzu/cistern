package maven

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/router"
)

func routes() Routes {
	return Routes{
		Upstream:     "https://repo1.maven.org/maven2",
		FileUpstream: "https://maven.aliyun.com/repository/public",
	}
}

// 制品（jar/pom/sources/校验和）走 file 上游 + 分片并行 + 跳过 HEAD。
func TestMatchPackageUsesFileUpstream(t *testing.T) {
	const p = "/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar"
	m := MatchMaven(p, routes())
	if m == nil {
		t.Fatal("package not matched")
	}
	if m.Platform != "maven" || m.Strategy != router.StrategyParallel {
		t.Fatalf("match = %+v", m)
	}
	// /maven2 前缀必须剥离，否则上游会 404
	want := "https://maven.aliyun.com/repository/public/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar"
	if m.TargetURL != want {
		t.Fatalf("target = %q, want %q", m.TargetURL, want)
	}
	if !m.ReadOnly || !m.SkipUpstreamHead || m.IsIndex {
		t.Fatalf("flags = %+v", m)
	}

	for _, extra := range []string{"-sources.jar", ".pom"} {
		path := "/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0" + extra
		if m := MatchMaven(path, routes()); m == nil || m.Strategy != router.StrategyParallel {
			t.Errorf("%q not routed as package: %+v", path, m)
		}
	}
	// 校验副文件按索引缓存：它们自身没有可信摘要，不能当制品入库
	for _, extra := range []string{".jar.sha1", ".pom.sha1", ".jar.sha256", ".jar.md5"} {
		path := "/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0" + extra
		m := MatchMaven(path, routes())
		if m == nil || m.Strategy != router.StrategyProxy || !m.IsIndex {
			t.Errorf("%q not routed as checksum metadata: %+v", path, m)
		}
	}
}

func TestMatchMetadataUsesMetaUpstream(t *testing.T) {
	for _, p := range []string{
		"/maven2/org/apache/commons/commons-lang3/maven-metadata.xml",
		"/org/apache/commons/commons-lang3/maven-metadata.xml",
	} {
		m := MatchMaven(p, routes())
		if m == nil {
			t.Fatalf("%q not matched", p)
		}
		if m.Strategy != router.StrategyProxy || !m.IsIndex || !m.SmallFileBoost || !m.ReadOnly {
			t.Fatalf("%q flags = %+v", p, m)
		}
		want := "https://repo1.maven.org/maven2/org/apache/commons/commons-lang3/maven-metadata.xml"
		if m.TargetURL != want {
			t.Fatalf("%q target = %q, want %q", p, m.TargetURL, want)
		}
	}
}

func TestMatchRejectsNonMavenPaths(t *testing.T) {
	for _, p := range []string{
		"/", "/health", "/simple/pip/", "/react",
		"/v2/library/ubuntu/manifests/latest",
		"/github.com/pkg/errors/@v/v0.9.1.zip",
		"/Qwen/Qwen2/resolve/main/model.safetensors",
		"/assets/app.js",
	} {
		if m := MatchMaven(p, routes()); m != nil {
			t.Errorf("%q should not be routed to maven: %+v", p, m)
		}
	}
}

func TestMatchRequiresUpstreams(t *testing.T) {
	const p = "/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar"
	if MatchMaven(p, Routes{}) != nil {
		t.Fatal("empty upstream routed")
	}
	if MatchMaven(p, Routes{Upstream: "https://a"}) != nil {
		t.Fatal("missing file upstream routed")
	}
}

func TestMatchTrimsTrailingSlashes(t *testing.T) {
	const p = "/maven2/org/x/y/1/y-1.pom"
	m := MatchMaven(p, Routes{Upstream: " https://a/ ", FileUpstream: "https://b/"})
	if m == nil || m.TargetURL != "https://b/org/x/y/1/y-1.pom" {
		t.Fatalf("match = %+v", m)
	}
}
