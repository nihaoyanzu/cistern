package maven

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

type fakeMavenBackend struct {
	bodies map[string]string
	puts   map[string][]byte
	status int
}

func (f *fakeMavenBackend) ProxyBytes(_ context.Context, _, rawURL string, _ http.Header, _ io.Reader, _ string, _ bool) (int, http.Header, []byte, error) {
	if f.status != 0 {
		return f.status, nil, nil, nil
	}
	if body, ok := f.bodies[rawURL]; ok {
		h := http.Header{}
		h.Set("Content-Type", "application/xml")
		h.Set("ETag", `"etag"`)
		return http.StatusOK, h, []byte(body), nil
	}
	return http.StatusNotFound, nil, nil, nil
}

func (f *fakeMavenBackend) PutBytes(key string, body []byte, _ string, _ int, _ cache.Meta) (*cache.Entry, error) {
	if f.puts == nil {
		f.puts = map[string][]byte{}
	}
	f.puts[key] = body
	return nil, nil
}

func (f *fakeMavenBackend) FetchSimpleIndex(context.Context, string, string, int, bool) ([]byte, string, error) {
	return nil, "", errors.New("not used")
}

func (f *fakeMavenBackend) FetchMetadata(context.Context, string, string, int, bool) ([]byte, error) {
	return nil, errors.New("not used")
}

func (f *fakeMavenBackend) RememberDigest(string, string) {}

const mavenParentPom = `<project>
  <groupId>org.demo</groupId>
  <artifactId>parent</artifactId>
  <version>1.0</version>
  <dependencyManagement><dependencies>
    <dependency><groupId>org.dep</groupId><artifactId>lib</artifactId><version>2.0</version></dependency>
  </dependencies></dependencyManagement>
</project>`

const mavenRootPom = `<project>
  <parent><groupId>org.demo</groupId><artifactId>parent</artifactId><version>1.0</version></parent>
  <artifactId>app</artifactId>
  <dependencies>
    <dependency><groupId>org.dep</groupId><artifactId>lib</artifactId></dependency>
    <dependency><groupId>junit</groupId><artifactId>junit</artifactId><version>4.13.2</version><scope>test</scope></dependency>
  </dependencies>
</project>`

const mavenDepPom = `<project>
  <groupId>org.dep</groupId>
  <artifactId>lib</artifactId>
  <version>2.0</version>
</project>`

func mavenTestConfig(enabled bool) config.Config {
	return config.Config{
		Cache: config.CacheConfig{IndexTTLSeconds: 60, PackageTTLSeconds: 600},
		Platforms: map[string]config.PlatformConfig{
			"maven": {Enabled: enabled, Upstream: "https://repo.example", FileUpstream: "https://repo.example"},
		},
	}
}

func TestPrefetchOwnershipAndPriority(t *testing.T) {
	p := &MavenPlatform{}
	if p.PrefetchPriority() != prefetchPriorityMaven || p.PrefetchPriority() != 90 {
		t.Fatalf("priority = %d", p.PrefetchPriority())
	}
	for _, item := range []string{
		"org.x:y:1.0",
		"org.x:y:1.0@pom",
		"https://repo1.maven.org/maven2/org/x/y/1/y-1.jar",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "not-a-coordinate", "requests>=2", "lodash@4.17.21", "https://example.com/foo"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
}

func TestExpandPrefetchItemResolvesParentsAndDeps(t *testing.T) {
	backend := &fakeMavenBackend{bodies: map[string]string{
		"https://repo.example/org/demo/app/1.0/app-1.0.pom":       mavenRootPom,
		"https://repo.example/org/demo/parent/1.0/parent-1.0.pom": mavenParentPom,
		"https://repo.example/org/dep/lib/2.0/lib-2.0.pom":        mavenDepPom,
	}}
	p := &MavenPlatform{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     mavenTestConfig(true),
		Backend: backend,
	}, "org.demo:app:1.0")
	if err != nil {
		t.Fatalf("ExpandPrefetchItem: %v", err)
	}
	want := []string{
		"https://repo.example/org/demo/app/1.0/app-1.0.pom",
		"https://repo.example/org/demo/app/1.0/app-1.0.jar",
		"https://repo.example/org/dep/lib/2.0/lib-2.0.pom",
		"https://repo.example/org/dep/lib/2.0/lib-2.0.jar",
	}
	if len(urls) != len(want) {
		t.Fatalf("urls = %v", urls)
	}
	for i, w := range want {
		if urls[i] != w {
			t.Errorf("urls[%d] = %q, want %q", i, urls[i], w)
		}
	}
	if len(backend.puts) == 0 {
		t.Fatal("poms not cached")
	}

	// 已是制品 URL 原样返回
	rawURL := "https://repo1.maven.org/maven2/org/x/y/1/y-1.jar"
	got, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{}, rawURL)
	if err != nil || len(got) != 1 || got[0] != rawURL {
		t.Fatalf("artifact URL = %v %v", got, err)
	}
}

func TestExpandPrefetchItemPomPackaging(t *testing.T) {
	backend := &fakeMavenBackend{bodies: map[string]string{
		"https://repo.example/org/demo/parent/1.0/parent-1.0.pom": mavenParentPom,
	}}
	p := &MavenPlatform{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     mavenTestConfig(true),
		Backend: backend,
	}, "org.demo:parent:1.0@pom")
	if err != nil {
		t.Fatalf("ExpandPrefetchItem: %v", err)
	}
	// pom 包装不下载 jar；DM 中的依赖会入队
	joined := strings.Join(urls, ",")
	if strings.Contains(joined, "parent-1.0.jar") {
		t.Fatalf("pom packaging downloaded jar: %v", urls)
	}
	if !strings.Contains(joined, "org/dep/lib/2.0/lib-2.0.jar") {
		t.Fatalf("missing managed dependency: %v", urls)
	}
}

func TestExpandPrefetchItemErrors(t *testing.T) {
	p := &MavenPlatform{}
	backend := &fakeMavenBackend{bodies: map[string]string{}}
	cases := []struct {
		name string
		cfg  config.Config
		item string
	}{
		{"invalid", mavenTestConfig(true), "not-a-coordinate"},
		{"disabled", mavenTestConfig(false), "org.x:y:1.0"},
		{"no upstream", config.Config{Platforms: map[string]config.PlatformConfig{"maven": {Enabled: true}}}, "org.x:y:1.0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background(), Cfg: c.cfg, Backend: backend}, c.item); err == nil {
				t.Fatal("expected error")
			}
		})
	}

	// 上游 POM 404：仍返回根坐标的 POM/JAR，但不报错
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background(), Cfg: mavenTestConfig(true), Backend: backend}, "org.x:y:1.0")
	if err != nil || len(urls) != 2 {
		t.Fatalf("404 pom = %v %v", urls, err)
	}
}

func TestNameTransformIndexAndProbe(t *testing.T) {
	p := &MavenPlatform{}
	if p.Name() != "maven" {
		t.Fatalf("Name = %q", p.Name())
	}
	body := []byte(`<metadata></metadata>`)
	res := p.TransformIndex(body, "application/xml", config.Config{}, "", "https://repo1.maven.org/maven2/org/x/y/maven-metadata.xml")
	if string(res.Body) != string(body) || res.ETag == "" || !strings.Contains(res.ContentType, "xml") {
		t.Fatalf("result = %+v", res)
	}
	res = p.TransformIndex(body, "", config.Config{}, "", "/org/x/y/maven-metadata.xml")
	if res.ContentType == "" {
		t.Fatal("empty content type")
	}

	if checks := p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: http.DefaultClient}); len(checks) != 1 || checks[0].OK {
		t.Fatalf("empty upstream = %+v", checks)
	}
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("pom"))
	}))
	defer srv.Close()
	checks := p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: srv.Client(), Cfg: config.PlatformConfig{Upstream: srv.URL}})
	if len(checks) != 1 || !checks[0].OK || path != "/junit/junit/4.13.2/junit-4.13.2.pom" {
		t.Fatalf("checks = %+v path=%q", checks, path)
	}
}
