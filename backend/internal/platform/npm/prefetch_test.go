package npm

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

type fakeNPMBackend struct {
	bodies map[string]string
	puts   map[string][]byte
	status int
}

func (f *fakeNPMBackend) ProxyBytes(_ context.Context, _, rawURL string, _ http.Header, _ io.Reader, _ string, _ bool) (int, http.Header, []byte, error) {
	if f.status != 0 {
		return f.status, nil, nil, nil
	}
	if body, ok := f.bodies[rawURL]; ok {
		h := http.Header{}
		h.Set("Content-Type", "application/json")
		h.Set("ETag", `"etag"`)
		return http.StatusOK, h, []byte(body), nil
	}
	return http.StatusNotFound, nil, nil, nil
}

func (f *fakeNPMBackend) PutBytes(key string, body []byte, _ string, _ int, _ cache.Meta) (*cache.Entry, error) {
	if f.puts == nil {
		f.puts = map[string][]byte{}
	}
	f.puts[key] = body
	return nil, nil
}

func (f *fakeNPMBackend) FetchSimpleIndex(context.Context, string, string, int, bool) ([]byte, string, error) {
	return nil, "", errors.New("not used")
}

func (f *fakeNPMBackend) FetchMetadata(context.Context, string, string, int, bool) ([]byte, error) {
	return nil, errors.New("not used")
}

func (f *fakeNPMBackend) RememberDigest(string, string) {}

func npmTestConfig(enabled bool) config.Config {
	return config.Config{
		Cache: config.CacheConfig{IndexTTLSeconds: 60, PackageTTLSeconds: 600},
		Platforms: map[string]config.PlatformConfig{
			"npm": {Enabled: enabled, Upstream: "https://registry.example", FileUpstream: "https://registry.example"},
		},
	}
}

func TestPrefetchOwnershipAndPriority(t *testing.T) {
	p := &NPMPlatform{}
	if p.PrefetchPriority() != prefetchPriorityNPM || p.PrefetchPriority() != 60 {
		t.Fatalf("priority = %d", p.PrefetchPriority())
	}
	for _, item := range []string{
		"lodash@4.17.21",
		"lodash@latest",
		"@scope/pkg@1.0.0",
		"https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "not a spec!", "org.x:y:1.0", "https://example.com/foo", "requests>=2"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
}

func TestExpandPrefetchItemWithDependencies(t *testing.T) {
	backend := &fakeNPMBackend{bodies: map[string]string{
		"https://registry.example/lodash": `{
		  "dist-tags": {"latest": "4.17.21"},
		  "versions": {"4.17.21": {
		    "dist": {"tarball": "https://registry.example/lodash/-/lodash-4.17.21.tgz"},
		    "dependencies": {"dep": "^1.0.0", "local": "workspace:*", "url": "https://x/y.tgz"}
		  }}
		}`,
		"https://registry.example/dep": `{
		  "dist-tags": {"latest": "1.2.0"},
		  "versions": {"1.2.0": {"dist": {"tarball": "https://registry.example/dep/-/dep-1.2.0.tgz"}}}
		}`,
		"https://registry.example/@scope%2Fpkg": `{
		  "versions": {"1.0.0": {"dist": {"tarball": "https://registry.example/@scope/pkg/-/pkg-1.0.0.tgz"}}}
		}`,
	}}
	p := &NPMPlatform{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     npmTestConfig(true),
		Backend: backend,
	}, "lodash@4.17.21")
	if err != nil {
		t.Fatalf("ExpandPrefetchItem: %v", err)
	}
	want := []string{
		"https://registry.example/lodash/-/lodash-4.17.21.tgz",
		"https://registry.example/dep/-/dep-1.2.0.tgz",
	}
	if len(urls) != 2 || urls[0] != want[0] || urls[1] != want[1] {
		t.Fatalf("urls = %v", urls)
	}
	if len(backend.puts) != 2 {
		t.Fatalf("puts = %v", backend.puts)
	}

	// scoped 包名需要 URL 转义
	urls, err = p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     npmTestConfig(true),
		Backend: backend,
	}, "@scope/pkg@1.0.0")
	if err != nil || len(urls) != 1 || !strings.Contains(urls[0], "@scope/pkg/-/pkg-1.0.0.tgz") {
		t.Fatalf("scoped = %v %v", urls, err)
	}

	// 已是 tarball URL 原样返回
	raw := "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz"
	urls, err = p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Cfg: npmTestConfig(true)}, raw)
	if err != nil || len(urls) != 1 || urls[0] != raw {
		t.Fatalf("tarball URL = %v %v", urls, err)
	}
}

func TestExpandPrefetchItemErrors(t *testing.T) {
	p := &NPMPlatform{}
	backend := &fakeNPMBackend{bodies: map[string]string{}}
	cases := []struct {
		name string
		cfg  config.Config
		item string
	}{
		{"invalid", npmTestConfig(true), "!!bad!!"},
		{"disabled", npmTestConfig(false), "lodash"},
		{"no upstream", config.Config{Platforms: map[string]config.PlatformConfig{"npm": {Enabled: true}}}, "lodash"},
		{"packument 404", npmTestConfig(true), "lodash"},
		{"no tarball", npmTestConfig(true), "broken"},
	}
	backend.bodies["https://registry.example/broken"] = `{"versions":{"1.0.0":{}}}`
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background(), Cfg: c.cfg, Backend: backend}, c.item); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestNameAndProbeAccess(t *testing.T) {
	p := &NPMPlatform{}
	if p.Name() != "npm" {
		t.Fatalf("Name = %q", p.Name())
	}
	if checks := p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: http.DefaultClient}); len(checks) != 1 || checks[0].OK {
		t.Fatalf("empty upstream = %+v", checks)
	}

	packument := `{"dist-tags":{"latest":"2.1.3"},"versions":{"2.1.3":{"dist":{"tarball":"TARBALL"}}}}`
	var tarballURL string
	var tarballHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ms":
			_, _ = w.Write([]byte(strings.ReplaceAll(packument, "TARBALL", tarballURL)))
		case "/ms/-/ms-2.1.3.tgz":
			tarballHits++
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("tgz"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tarballURL = srv.URL + "/ms/-/ms-2.1.3.tgz"
	checks := p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: srv.Client(), Cfg: config.PlatformConfig{Upstream: srv.URL}})
	if len(checks) != 2 || !checks[0].OK || !checks[1].OK || tarballHits == 0 {
		t.Fatalf("checks = %+v hits=%d", checks, tarballHits)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer bad.Close()
	checks = p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: bad.Client(), Cfg: config.PlatformConfig{Upstream: bad.URL}})
	if len(checks) != 1 || checks[0].OK {
		t.Fatalf("500 checks = %+v", checks)
	}

	noTarball := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer noTarball.Close()
	checks = p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: noTarball.Client(), Cfg: config.PlatformConfig{Upstream: noTarball.URL}})
	if len(checks) != 2 || !checks[0].OK || !checks[1].OK {
		t.Fatalf("fallback checks = %+v", checks)
	}
}
