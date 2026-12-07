package docker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

type recordingBackend struct {
	mu      sync.Mutex
	puts    map[string][]byte
	putErr  error
	putCall int
}

func (b *recordingBackend) ProxyBytes(context.Context, string, string, http.Header, io.Reader, string, bool) (int, http.Header, []byte, error) {
	return 0, nil, nil, errors.New("not used")
}

func (b *recordingBackend) PutBytes(key string, body []byte, _ string, _ int, _ cache.Meta) (*cache.Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.putCall++
	if b.puts == nil {
		b.puts = map[string][]byte{}
	}
	b.puts[key] = append([]byte(nil), body...)
	return &cache.Entry{Key: key}, b.putErr
}

func (b *recordingBackend) FetchSimpleIndex(context.Context, string, string, int, bool) ([]byte, string, error) {
	return nil, "", errors.New("not used")
}

func (b *recordingBackend) FetchMetadata(context.Context, string, string, int, bool) ([]byte, error) {
	return nil, errors.New("not used")
}

func (b *recordingBackend) RememberDigest(string, string) {}

func dockerCfg(upstream string, enabled bool) config.Config {
	return config.Config{
		Platforms: map[string]config.PlatformConfig{
			"docker": {Enabled: enabled, Upstream: upstream},
		},
	}
}

func TestOwnsPrefetchItem(t *testing.T) {
	p := &DockerPlatform{}
	for _, item := range []string{"library/nginx:latest", "nginx:latest", "https://registry.example/v2/library/nginx/blobs/sha256:abc"} {
		if !p.OwnsPrefetchItem(item) {
			t.Fatalf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "#comment", "https://example.com/file.whl", "a b c"} {
		if p.OwnsPrefetchItem(item) {
			t.Fatalf("OwnsPrefetchItem(%q) = true", item)
		}
	}
	if p.PrefetchPriority() != prefetchPriorityDocker {
		t.Fatalf("priority = %d", p.PrefetchPriority())
	}
}

func TestExpandPrefetchItemBlobPassthrough(t *testing.T) {
	p := &DockerPlatform{}
	item := "https://registry.example/v2/library/nginx/blobs/sha256:abc"
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background()}, item)
	if err != nil || len(urls) != 1 || urls[0] != item {
		t.Fatalf("urls=%v err=%v", urls, err)
	}
}

func TestExpandPrefetchItemValidation(t *testing.T) {
	p := &DockerPlatform{}
	backend := &recordingBackend{}
	if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background(), Backend: backend}, "not a valid ref"); err == nil {
		t.Fatal("invalid ref should error")
	}
	if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background(), Backend: backend, Cfg: dockerCfg("http://x", false)}, "nginx:latest"); err == nil {
		t.Fatal("disabled platform should error")
	}
	if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{Ctx: context.Background(), Backend: backend, Cfg: dockerCfg("", true)}, "nginx:latest"); err == nil {
		t.Fatal("empty upstream should error")
	}
}

func TestExpandPrefetchItemSingleManifest(t *testing.T) {
	const body = `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json",` +
		`"config":{"digest":"sha256:111111"},"layers":[{"digest":"sha256:222222"},{"digest":"sha256:333333"}]}`
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/manifests/latest") {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
		_, _ = w.Write([]byte(body))
	}))
	defer registry.Close()

	p := &DockerPlatform{}
	backend := &recordingBackend{}
	cfg := dockerCfg(registry.URL, true)
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     cfg,
		Backend: backend,
		Log:     zap.NewNop(),
	}, "library/nginx:latest")
	if err != nil {
		t.Fatal(err)
	}
	if len(urls) != 3 {
		t.Fatalf("urls = %v", urls)
	}
	joined := strings.Join(urls, "\n")
	for _, d := range []string{"sha256:111111", "sha256:222222", "sha256:333333"} {
		if !strings.Contains(joined, "/v2/library/nginx/blobs/"+d) {
			t.Fatalf("missing %s in %v", d, urls)
		}
	}
	// 4 个 accept 变体 × 1 个 manifest。
	if backend.putCall != 4 || len(backend.puts) != 4 {
		t.Fatalf("puts = %d unique=%d", backend.putCall, len(backend.puts))
	}
	for key, b := range backend.puts {
		if !strings.Contains(key, "docker:index:") || string(b) != body {
			t.Fatalf("bad put %s", key)
		}
	}
}

func TestExpandPrefetchItemManifestList(t *testing.T) {
	const list = `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.list.v2+json",` +
		`"manifests":[{"digest":"sha256:aaaa","platform":{"os":"linux","architecture":"amd64"}},` +
		`{"digest":"sha256:bbbb","platform":{"os":"linux","architecture":"arm64"}}]}`
	const child = `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json",` +
		`"config":{"digest":"sha256:cccc"},"layers":[{"digest":"sha256:dddd"}]}`
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "sha256:aaaa") {
			w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
			_, _ = w.Write([]byte(child))
			return
		}
		w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.list.v2+json")
		_, _ = w.Write([]byte(list))
	}))
	defer registry.Close()

	p := &DockerPlatform{}
	backend := &recordingBackend{}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     dockerCfg(registry.URL, true),
		Backend: backend,
	}, "library/nginx:latest")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(urls, "\n")
	if !strings.Contains(joined, "sha256:cccc") || !strings.Contains(joined, "sha256:dddd") {
		t.Fatalf("urls = %v", urls)
	}
	if strings.Contains(joined, "sha256:bbbb") {
		t.Fatalf("unselected arch leaked: %v", urls)
	}
}

func TestExpandPrefetchItemNoMatchingArch(t *testing.T) {
	const list = `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.list.v2+json",` +
		`"manifests":[{"digest":"sha256:aaaa","platform":{"os":"plan9","architecture":"mips"}}]}`
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.list.v2+json")
		_, _ = w.Write([]byte(list))
	}))
	defer registry.Close()

	p := &DockerPlatform{}
	_, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     dockerCfg(registry.URL, true),
		Backend: &recordingBackend{},
	}, "library/nginx:latest")
	if err == nil || !strings.Contains(err.Error(), "无匹配架构") {
		t.Fatalf("err = %v", err)
	}
}

func TestExpandPrefetchItemUpstreamFailureAndPutError(t *testing.T) {
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer registry.Close()

	p := &DockerPlatform{}
	if _, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     dockerCfg(registry.URL, true),
		Backend: &recordingBackend{},
	}, "library/nginx:latest"); err == nil {
		t.Fatal("upstream 500 should error")
	}

	const body = `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json",` +
		`"config":{"digest":"sha256:111111"},"layers":[]}`
	okRegistry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer okRegistry.Close()
	backend := &recordingBackend{putErr: errors.New("disk full")}
	urls, err := p.ExpandPrefetchItem(platform.PrefetchExpandEnv{
		Ctx:     context.Background(),
		Cfg:     dockerCfg(okRegistry.URL, true),
		Backend: backend,
		Log:     zap.NewNop(),
	}, "library/nginx:latest")
	if err != nil {
		t.Fatalf("cache put failure must not fail expansion: %v", err)
	}
	if len(urls) != 1 || !strings.Contains(urls[0], "sha256:111111") {
		t.Fatalf("urls = %v", urls)
	}
}
