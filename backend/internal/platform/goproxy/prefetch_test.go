package goproxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

type fakeGoproxyBackend struct {
	bodies  map[string]string
	headers map[string]http.Header
	status  int
	err     error
	puts    map[string][]byte
}

func (f *fakeGoproxyBackend) ProxyBytes(_ context.Context, _, rawURL string, _ http.Header, _ io.Reader, _ string, _ bool) (int, http.Header, []byte, error) {
	if f.err != nil {
		return 0, nil, nil, f.err
	}
	if f.status != 0 {
		return f.status, nil, nil, nil
	}
	if body, ok := f.bodies[rawURL]; ok {
		h := http.Header{}
		h.Set("Content-Type", "text/plain")
		if extra, ok := f.headers[rawURL]; ok {
			for k, v := range extra {
				h[k] = v
			}
		}
		return http.StatusOK, h, []byte(body), nil
	}
	return http.StatusNotFound, nil, nil, nil
}

func (f *fakeGoproxyBackend) PutBytes(key string, body []byte, _ string, _ int, _ cache.Meta) (*cache.Entry, error) {
	if f.puts == nil {
		f.puts = map[string][]byte{}
	}
	f.puts[key] = body
	return nil, nil
}

func (f *fakeGoproxyBackend) FetchSimpleIndex(context.Context, string, string, int, bool) ([]byte, string, error) {
	return nil, "", errors.New("not used")
}

func (f *fakeGoproxyBackend) FetchMetadata(context.Context, string, string, int, bool) ([]byte, error) {
	return nil, errors.New("not used")
}

func (f *fakeGoproxyBackend) RememberDigest(string, string) {}

func goproxyTestConfig(enabled bool) config.Config {
	return config.Config{
		Cache: config.CacheConfig{IndexTTLSeconds: 60},
		Platforms: map[string]config.PlatformConfig{
			"goproxy": {
				Enabled: enabled, Upstream: "https://goproxy.example/",
				MetadataUpstream: "https://sum.example/",
			},
		},
	}
}

func TestOwnsPrefetchItem(t *testing.T) {
	p := &GoproxyPlatform{}
	for _, item := range []string{
		"https://goproxy.cn/github.com/foo/bar/@v/v1.2.3.zip",
		"https://goproxy.cn/github.com/foo/bar/@v/list",
		"github.com/foo/bar@v1.2.3",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "requests>=2", "lodash@4.17.21", "org.x:y:1.0"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
}

func TestExpandPrefetchItemArtifactURL(t *testing.T) {
	p := &GoproxyPlatform{}
	raw := "https://goproxy.cn/github.com/foo/bar/@v/v1.2.3.zip"
	got, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{}, raw)
	if err != nil || len(got) != 1 || got[0] != raw {
		t.Fatalf("artifact URL = %v %v", got, err)
	}
}

func TestExpandPrefetchItemResolvesAndCaches(t *testing.T) {
	infoURL := "https://goproxy.example/github.com/foo/bar/@v/v1.2.3.info"
	lookupURL := "https://sum.example/sumdb/sum.golang.org/lookup/github.com/foo/bar@v1.2.3"
	backend := &fakeGoproxyBackend{
		bodies: map[string]string{
			infoURL:   `{"Version":"v1.2.3","Time":"2026-01-01T00:00:00Z"}`,
			lookupURL: "1234\ngithub.com/foo/bar v1.2.3 h1:abc=\n",
		},
		headers: map[string]http.Header{
			infoURL: {"ETag": {`"info-etag"`}},
		},
	}
	p := &GoproxyPlatform{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     goproxyTestConfig(true),
		Backend: backend,
		Log:     zap.NewNop(),
	}, "github.com/foo/bar@v1.2.3")
	if err != nil {
		t.Fatalf("ExpandPrefetchItem: %v", err)
	}
	want := []string{
		"https://goproxy.example/github.com/foo/bar/@v/v1.2.3.mod",
		"https://goproxy.example/github.com/foo/bar/@v/v1.2.3.zip",
	}
	if len(urls) != len(want) {
		t.Fatalf("urls = %v", urls)
	}
	for i := range want {
		if urls[i] != want[i] {
			t.Fatalf("urls[%d] = %q, want %q", i, urls[i], want[i])
		}
	}
	if len(backend.puts) != 2 {
		t.Fatalf("cached index bodies = %d, want 2", len(backend.puts))
	}
	for key, body := range backend.puts {
		if len(body) == 0 {
			t.Fatalf("empty index cached at %q", key)
		}
	}
}

func TestExpandPrefetchItemUpstreamFailureStillReturnsArtifacts(t *testing.T) {
	backend := &fakeGoproxyBackend{
		status: http.StatusInternalServerError,
		err:    errors.New("boom"),
	}
	p := &GoproxyPlatform{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     goproxyTestConfig(true),
		Backend: backend,
		Log:     zap.NewNop(),
	}, "github.com/foo/bar@v1.2.3")
	if err != nil {
		t.Fatalf("index failure should not fail expansion: %v", err)
	}
	if len(urls) != 2 {
		t.Fatalf("urls = %v", urls)
	}
	if len(backend.puts) != 0 {
		t.Fatalf("failed index cached: %v", backend.puts)
	}
}

func TestExpandPrefetchItemErrors(t *testing.T) {
	p := &GoproxyPlatform{}
	backend := &fakeGoproxyBackend{}
	cases := []struct {
		name string
		cfg  config.Config
		item string
	}{
		{"invalid", goproxyTestConfig(true), "not-a-module"},
		{"disabled", goproxyTestConfig(false), "github.com/foo/bar@v1.2.3"},
		{"missing platform", config.Config{}, "github.com/foo/bar@v1.2.3"},
		{"no upstream", config.Config{Platforms: map[string]config.PlatformConfig{"goproxy": {Enabled: true, MetadataUpstream: "https://sum.example"}}}, "github.com/foo/bar@v1.2.3"},
		{"no sumdb", config.Config{Platforms: map[string]config.PlatformConfig{"goproxy": {Enabled: true, Upstream: "https://goproxy.example"}}}, "github.com/foo/bar@v1.2.3"},
		{"bad version", goproxyTestConfig(true), "github.com/foo/bar@1.0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background(), Cfg: c.cfg, Backend: backend}, c.item); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestPrefetchPriority(t *testing.T) {
	p := &GoproxyPlatform{}
	if p.PrefetchPriority() != prefetchPriorityGoproxy || p.PrefetchPriority() != 80 {
		t.Fatalf("priority = %d", p.PrefetchPriority())
	}
}
