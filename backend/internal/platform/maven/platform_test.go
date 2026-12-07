package maven

import (
	"net/http"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

func TestTextDetection(t *testing.T) {
	p := &MavenPlatform{}
	if p.TextDetectPriority() != 70 {
		t.Fatalf("priority = %d", p.TextDetectPriority())
	}

	pom := `<project><groupId>org.x</groupId><artifactId>demo</artifactId><version>1</version>
<dependencies><dependency><groupId>com.google.guava</groupId><artifactId>guava</artifactId><version>33.0.0-jre</version></dependency></dependencies></project>`
	res, ok := p.ParsePrefetchText(pom)
	if !ok || res.Kind != "maven_pom" || len(res.Items) != 1 || res.Items[0] != "com.google.guava:guava:33.0.0-jre" {
		t.Fatalf("pom result = %+v ok=%v", res, ok)
	}

	// ResolvePrefetchText 无回源后端时等价于本地解析
	res, ok = p.ResolvePrefetchText(platform.PrefetchExpandEnv{}, pom)
	if !ok || len(res.Items) != 1 {
		t.Fatalf("resolve pom without backend = %+v ok=%v", res, ok)
	}

	gradle := `dependencies {
  implementation("com.google.guava:guava:33.0.0-jre")
  testImplementation 'junit:junit:4.13.2'
}`
	res, ok = p.ParsePrefetchText(gradle)
	if !ok || res.Kind != "maven_build_gradle" || len(res.Items) != 1 {
		t.Fatalf("gradle result = %+v ok=%v", res, ok)
	}

	gav := "com.google.guava:guava:33.0.0-jre\norg.slf4j:slf4j-api:2.0.13\n"
	res, ok = p.ParsePrefetchText(gav)
	if !ok || res.Kind != "maven_gav" || len(res.Items) != 2 {
		t.Fatalf("gav result = %+v ok=%v", res, ok)
	}

	toml := `[versions]
guava = "33.0.0-jre"

[libraries]
guava = { module = "com.google.guava:guava", version.ref = "guava" }
`
	res, ok = p.ParsePrefetchText(toml)
	if !ok || res.Kind != "maven_libs_versions" || len(res.Items) != 1 {
		t.Fatalf("libs.versions result = %+v ok=%v", res, ok)
	}

	props := "guava=com.google.guava:guava:33.0.0-jre\n"
	if !p.LookLikePrefetchText(props) {
		t.Fatal("gradle properties not recognised")
	}
	res, ok = p.ParsePrefetchText(props)
	if ok && res.Kind != "maven_gradle_props" {
		t.Fatalf("props kind = %q", res.Kind)
	}

	for name, text := range map[string]string{
		"empty":        "",
		"requirements": "requests==2.0\n",
		"go mod":       "module x\nrequire github.com/a/b v1.0.0\n",
		"package json": `{"name":"x","dependencies":{"react":"^18"}}`,
	} {
		if p.LookLikePrefetchText(text) {
			t.Errorf("%s recognised as maven", name)
		}
		if _, ok := p.ParsePrefetchText(text); ok {
			t.Errorf("%s parsed as maven", name)
		}
	}
}

func TestPrefetchOwnership(t *testing.T) {
	p := &MavenPlatform{}
	for _, item := range []string{
		"com.google.guava:guava:33.0.0-jre",
		"org.slf4j:slf4j-api:2.0.13",
		"https://repo1.maven.org/maven2/org/x/y/1/y-1.jar",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "lodash@4", "rsc.io/quote@v1.0.0", "owner/repo"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
	if p.PrefetchPriority() != 90 {
		t.Fatalf("prefetch priority = %d", p.PrefetchPriority())
	}
}

func TestCapabilities(t *testing.T) {
	p := &MavenPlatform{}
	if got := p.DetectIndexContentType("", "", []byte("x")); got == "" {
		t.Fatal("index content type empty")
	}
	key, digest := p.PackageCacheIdentity("/maven2/org/x/y/1/y-1.jar", "https://r/org/x/y/1/y-1.jar", http.Header{}, "default-key")
	if key != "maven:pkg:default-key" || digest != "" {
		t.Fatalf("identity = %q %q", key, digest)
	}
}

func TestRouteVariants(t *testing.T) {
	p := &MavenPlatform{}
	cfg := config.PlatformConfig{
		Upstream:     "https://repo1.maven.org/maven2",
		FileUpstream: "https://repo1.maven.org/maven2",
	}
	for _, path := range []string{"/", "/react", "/simple/pip", "/v2/x", "/@v/v1.0.0.zip", "/o/r/resolve/main/x"} {
		if m := p.Route(path, cfg); m != nil {
			t.Errorf("Route(%q) = %+v", path, m)
		}
	}
	if m := p.Route("/org/x/y/maven-metadata.xml", cfg); m == nil || !m.IsIndex {
		t.Fatalf("metadata route = %+v", m)
	}
	if m := p.Route("/org/x/y/1/y-1.jar", cfg); m == nil || m.Strategy != "parallel" || !m.SkipUpstreamHead {
		t.Fatalf("artifact route = %+v", m)
	}
	if m := p.Route("/org/x/y/1/y-1.pom", cfg); m == nil {
		t.Fatal("pom route missing")
	}
}
