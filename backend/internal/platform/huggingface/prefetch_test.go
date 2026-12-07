package huggingface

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

type fakeHFBackend struct {
	bodies  map[string]string
	headers map[string]http.Header
	status  int
	puts    int
}

func (f *fakeHFBackend) ProxyBytes(_ context.Context, _, rawURL string, _ http.Header, _ io.Reader, _ string, _ bool) (int, http.Header, []byte, error) {
	if f.status != 0 {
		return f.status, nil, nil, nil
	}
	if body, ok := f.bodies[rawURL]; ok {
		h := http.Header{}
		h.Set("Content-Type", "application/json")
		if extra := f.headers[rawURL]; extra != nil {
			for k, v := range extra {
				h[k] = v
			}
		}
		return http.StatusOK, h, []byte(body), nil
	}
	return http.StatusNotFound, nil, nil, nil
}

func (f *fakeHFBackend) PutBytes(string, []byte, string, int, cache.Meta) (*cache.Entry, error) {
	f.puts++
	return nil, nil
}

func (f *fakeHFBackend) FetchSimpleIndex(context.Context, string, string, int, bool) ([]byte, string, error) {
	return nil, "", errors.New("not used")
}

func (f *fakeHFBackend) FetchMetadata(context.Context, string, string, int, bool) ([]byte, error) {
	return nil, errors.New("not used")
}

func (f *fakeHFBackend) RememberDigest(string, string) {}

func hfTestConfig(enabled bool) config.Config {
	return config.Config{
		Cache: config.CacheConfig{IndexTTLSeconds: 60},
		Platforms: map[string]config.PlatformConfig{
			"huggingface": {
				Enabled:      enabled,
				Upstream:     "https://huggingface.co",
				FileUpstream: "https://cdn.example",
			},
		},
	}
}

const hfTreeBody = `[
  {"type":"file","path":"config.json","size":10},
  {"type":"file","path":"model.bin","size":100},
  {"type":"file","path":"sub/weights.bin","size":200},
  {"type":"directory","path":"sub"}
]`

func TestPrefetchOwnershipAndPriority(t *testing.T) {
	p := &HuggingFacePlatform{}
	if p.PrefetchPriority() != prefetchPriorityHF || p.PrefetchPriority() != 100 {
		t.Fatalf("priority = %d", p.PrefetchPriority())
	}
	for _, item := range []string{
		"owner/repo",
		"owner/repo:config.json",
		"datasets/owner/repo",
		"https://huggingface.co/owner/repo/resolve/main/model.bin",
		"https://huggingface.co/api/models/owner/repo/tree/main",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "not a repo", "lodash@4.17.21", "org.x:y:1.0", "https://example.com/foo"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
}

func TestExpandPrefetchItemAllFiles(t *testing.T) {
	treeURL := "https://huggingface.co/api/models/owner/repo/tree/main?recursive=true"
	backend := &fakeHFBackend{bodies: map[string]string{treeURL: hfTreeBody}}
	p := &HuggingFacePlatform{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     hfTestConfig(true),
		Backend: backend,
	}, "owner/repo")
	if err != nil {
		t.Fatalf("ExpandPrefetchItem: %v", err)
	}
	want := []string{
		"https://cdn.example/owner/repo/resolve/main/config.json",
		"https://cdn.example/owner/repo/resolve/main/model.bin",
		"https://cdn.example/owner/repo/resolve/main/sub/weights.bin",
	}
	if len(urls) != len(want) {
		t.Fatalf("urls = %v", urls)
	}
	for i, w := range want {
		if urls[i] != w {
			t.Errorf("urls[%d] = %q, want %q", i, urls[i], w)
		}
	}
	if backend.puts != 1 {
		t.Fatalf("puts = %d", backend.puts)
	}

	// selector 只取匹配文件（支持精确文件名或目录前缀）
	urls, err = p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     hfTestConfig(true),
		Backend: backend,
	}, "owner/repo:model.bin")
	if err != nil || len(urls) != 1 || !strings.Contains(urls[0], "model.bin") {
		t.Fatalf("file selector = %v %v", urls, err)
	}
	urls, err = p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     hfTestConfig(true),
		Backend: backend,
	}, "owner/repo:sub")
	if err != nil || len(urls) != 1 || !strings.Contains(urls[0], "sub/weights.bin") {
		t.Fatalf("dir selector = %v %v", urls, err)
	}

	// datasets 类型与 revision
	dsTree := "https://huggingface.co/api/datasets/owner/data/tree/v2?recursive=true"
	backend.bodies[dsTree] = hfTreeBody
	urls, err = p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     hfTestConfig(true),
		Backend: backend,
	}, "datasets/owner/data@v2:config.json")
	if err != nil || len(urls) != 1 || urls[0] != "https://cdn.example/datasets/owner/data/resolve/v2/config.json" {
		t.Fatalf("datasets = %v %v", urls, err)
	}

	// 已是制品 URL / package 或 API URL 原样返回
	for _, raw := range []string{
		"https://huggingface.co/owner/repo/resolve/main/model.bin",
		"https://huggingface.co/api/models/owner/repo/tree/main",
	} {
		urls, err = p.ExpandPrefetchItem(platform.PrefetchExpandEnv{}, raw)
		if err != nil || len(urls) != 1 || urls[0] != raw {
			t.Fatalf("direct %q = %v %v", raw, urls, err)
		}
	}
}

func TestExpandPrefetchItemErrors(t *testing.T) {
	p := &HuggingFacePlatform{}
	treeURL := "https://huggingface.co/api/models/owner/repo/tree/main?recursive=true"
	cases := []struct {
		name string
		cfg  config.Config
		item string
	}{
		{"invalid", hfTestConfig(true), "not a repo"},
		{"disabled", hfTestConfig(false), "owner/repo"},
		{"no upstream", config.Config{Platforms: map[string]config.PlatformConfig{"huggingface": {Enabled: true, FileUpstream: "https://cdn.example"}}}, "owner/repo"},
		{"no file upstream", config.Config{Platforms: map[string]config.PlatformConfig{"huggingface": {Enabled: true, Upstream: "https://huggingface.co"}}}, "owner/repo"},
		{"tree 404", hfTestConfig(true), "owner/missing"},
		{"file not found", hfTestConfig(true), "owner/repo:missing.bin"},
		{"bad json", hfTestConfig(true), "owner/bad"},
	}
	backend := &fakeHFBackend{bodies: map[string]string{
		treeURL: hfTreeBody,
		"https://huggingface.co/api/models/owner/bad/tree/main?recursive=true": "not json",
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background(), Cfg: c.cfg, Backend: backend}, c.item); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestExpandPrefetchItemRetryThenCancel(t *testing.T) {
	p := &HuggingFacePlatform{}
	backend := &fakeHFBackend{
		status:  http.StatusTooManyRequests,
		headers: map[string]http.Header{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: ctx, Cfg: hfTestConfig(true), Backend: backend}, "owner/repo"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestNameTransformIndexAndProbe(t *testing.T) {
	p := &HuggingFacePlatform{}
	if p.Name() != "huggingface" {
		t.Fatalf("Name = %q", p.Name())
	}
	if checks := p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: http.DefaultClient}); len(checks) != 1 || checks[0].OK {
		t.Fatalf("empty upstream = %+v", checks)
	}
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		path = r.URL.Path
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("cfg"))
	}))
	defer srv.Close()
	checks := p.ProbeAccess(platform.AccessProbeEnv{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Cfg:    config.PlatformConfig{Upstream: srv.URL, UpstreamToken: "secret"},
	})
	if len(checks) != 1 || !checks[0].OK {
		t.Fatalf("checks = %+v", checks)
	}
	if path != "/gpt2/resolve/main/config.json" || auth != "Bearer secret" {
		t.Fatalf("path=%q auth=%q", path, auth)
	}
}
