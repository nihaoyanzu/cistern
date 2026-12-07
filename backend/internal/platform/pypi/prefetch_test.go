package pypi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

type fakePrefetchBackend struct {
	indices map[string]string
	metas   map[string]string
	digests map[string]string
}

func (f *fakePrefetchBackend) ProxyBytes(context.Context, string, string, http.Header, io.Reader, string, bool) (int, http.Header, []byte, error) {
	return 0, nil, nil, errors.New("not used")
}

func (f *fakePrefetchBackend) PutBytes(string, []byte, string, int, cache.Meta) (*cache.Entry, error) {
	return nil, nil
}

func (f *fakePrefetchBackend) FetchSimpleIndex(_ context.Context, indexURL, _ string, _ int, _ bool) ([]byte, string, error) {
	if body, ok := f.indices[indexURL]; ok {
		return []byte(body), "text/html", nil
	}
	return nil, "", fmt.Errorf("index missing: %s", indexURL)
}

func (f *fakePrefetchBackend) FetchMetadata(_ context.Context, metaURL, _ string, _ int, _ bool) ([]byte, error) {
	if body, ok := f.metas[metaURL]; ok {
		return []byte(body), nil
	}
	return nil, fmt.Errorf("metadata missing: %s", metaURL)
}

func (f *fakePrefetchBackend) RememberDigest(rawURL, sha string) {
	if f.digests == nil {
		f.digests = map[string]string{}
	}
	f.digests[rawURL] = sha
}

const testDigestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const testDigestB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func prefetchTestConfig(enabled bool) config.Config {
	return config.Config{
		Cache: config.CacheConfig{IndexTTLSeconds: 60},
		Platforms: map[string]config.PlatformConfig{
			"pypi": {
				Enabled:          enabled,
				Upstream:         "https://pypi.example/simple",
				FileUpstream:     "https://files.example",
				MetadataUpstream: "https://files.example",
			},
		},
		Scheduler: config.SchedulerConfig{Prefetch: config.PrefetchConfig{
			ArtifactMode:    "portable",
			TargetPython:    []string{"3.10"},
			TargetPlatforms: []string{"linux"},
		}},
	}
}

func demoIndex() string {
	link := func(name, digest string) string {
		return `<a href="https://files.example/packages/demo/` + name + `#sha256=` + digest + `">` + name + `</a>`
	}
	return strings.Join([]string{
		link("demo-1.0.0.tar.gz", testDigestA),
		link("demo-1.0.0-py3-none-any.whl", testDigestA),
		link("demo-1.0.0-cp310-cp310-manylinux_2_17_x86_64.whl", testDigestA),
		link("demo-1.0.0-cp310-cp310-manylinux_2_17_aarch64.whl", testDigestA),
		link("demo-1.0.0-cp310-cp310-win_amd64.whl", testDigestA),
	}, "\n")
}

func TestPrefetchOwnership(t *testing.T) {
	p := &PyPIPlatform{}
	if p.PrefetchPriority() != prefetchPriorityPyPI {
		t.Fatalf("priority = %d", p.PrefetchPriority())
	}
	for _, item := range []string{"requests", "requests>=2.0", "flask", "torch[vision]~=2.0", "numpy==1.26.0"} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{
		"", "http://pypi.org/simple/", "https://pypi.org/simple/x/",
		"3.11", "linux", "bad!!spec", "-r other.txt",
	} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
}

func TestExpandPrefetchItemWithDependencies(t *testing.T) {
	backend := &fakePrefetchBackend{
		indices: map[string]string{
			"https://pypi.example/simple/demo/": demoIndex(),
			"https://pypi.example/simple/dep/":  `<a href="https://files.example/packages/dep/dep-2.0.0.tar.gz#sha256=` + testDigestB + `">dep-2.0.0.tar.gz</a>`,
		},
		metas: map[string]string{
			"https://files.example/packages/demo/demo-1.0.0-py3-none-any.whl.metadata": strings.Join([]string{
				`Requires-Dist: dep>=2 ; python_version >= "3.8"`,
				`Requires-Dist: winonly; sys_platform == "win32"`,
				`Requires-Dist: broken!!spec`,
			}, "\n"),
		},
	}
	p := &PyPIPlatform{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     prefetchTestConfig(true),
		Backend: backend,
	}, "demo==1.0.0")
	if err != nil {
		t.Fatalf("ExpandPrefetchItem: %v", err)
	}
	if len(urls) != 4 {
		t.Fatalf("urls = %v", urls)
	}
	joined := strings.Join(urls, ",")
	for _, want := range []string{
		"/packages/demo/demo-1.0.0.tar.gz",
		"demo-1.0.0-py3-none-any.whl",
		"demo-1.0.0-cp310-cp310-manylinux_2_17_x86_64.whl",
		"/packages/dep/dep-2.0.0.tar.gz",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %v", want, urls)
		}
	}
	if strings.Contains(joined, "aarch64") || strings.Contains(joined, "win_amd64") {
		t.Errorf("unexpected platform file in %v", urls)
	}
	if len(backend.digests) != 6 {
		t.Errorf("digests = %v", backend.digests)
	}
}

func TestExpandPrefetchItemWithoutMetadata(t *testing.T) {
	backend := &fakePrefetchBackend{
		indices: map[string]string{
			"https://pypi.example/simple/demo/": demoIndex(),
		},
	}
	p := &PyPIPlatform{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     prefetchTestConfig(true),
		Backend: backend,
	}, "demo")
	if err != nil {
		t.Fatalf("ExpandPrefetchItem: %v", err)
	}
	if len(urls) != 3 {
		t.Fatalf("urls = %v", urls)
	}
}

func TestExpandPrefetchItemErrors(t *testing.T) {
	p := &PyPIPlatform{}
	backend := &fakePrefetchBackend{indices: map[string]string{}}

	cases := []struct {
		name string
		cfg  config.Config
		item string
	}{
		{"disabled", prefetchTestConfig(false), "demo"},
		{"no upstream", config.Config{Platforms: map[string]config.PlatformConfig{"pypi": {Enabled: true}}}, "demo"},
		{"invalid spec", prefetchTestConfig(true), "bad!!spec"},
		{"version-only", prefetchTestConfig(true), "3.11"},
		{"missing index", prefetchTestConfig(true), "demo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
				Ctx:     context.Background(),
				Cfg:     c.cfg,
				Backend: backend,
			}, c.item); err == nil {
				t.Fatal("expected error")
			}
		})
	}

	// 版本不满足
	backend.indices["https://pypi.example/simple/demo/"] = demoIndex()
	if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     prefetchTestConfig(true),
		Backend: backend,
	}, "demo>=9"); err == nil || !strings.Contains(err.Error(), "索引") {
		t.Fatalf("version mismatch error = %v", err)
	}

	// 有匹配版本但全部被平台策略过滤
	backend.indices["https://pypi.example/simple/onlywin/"] = `<a href="https://files.example/packages/onlywin/onlywin-1.0.0-cp310-cp310-win_amd64.whl#sha256=` + testDigestA + `">onlywin</a>`
	if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     prefetchTestConfig(true),
		Backend: backend,
	}, "onlywin"); err == nil || !strings.Contains(err.Error(), "均不符合预取策略") {
		t.Fatalf("filtered error = %v", err)
	}
}
