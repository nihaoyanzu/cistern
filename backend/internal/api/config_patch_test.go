package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

func TestConfigPatchesPreserveConcurrentPlatformFields(t *testing.T) {
	cfg, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer cfg.Close()
	cacheManager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cacheManager.Close()
	initial := cfg.Get()
	server := &Server{cfg: cfg, cache: cacheManager, limiters: ratelimit.NewRegistry(initial.RateLimit, initial.Scheduler.Prefetch.IdleQuotaRatio)}
	put := func(body string) {
		t.Helper()
		request := httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader(body))
		response := httptest.NewRecorder()
		server.putConfig(response, request)
		if response.Code != 200 {
			t.Fatalf("config update status %d: %s", response.Code, response.Body.String())
		}
	}
	put(`{"platform_patches":{"npm":{"upstream":"https://registry.example.test"}}}`)
	put(`{"download":{"concurrency":7,"chunk_size":2097152,"min_size":1024}}`)
	current := cfg.Get().Platforms["npm"]
	if current.Upstream != "https://registry.example.test" || current.Download.Concurrency != 7 {
		t.Fatalf("download update overwrote upstream: %+v", current)
	}
	put(`{"platform_patches":{"npm":{"enabled":false}}}`)
	current = cfg.Get().Platforms["npm"]
	if current.Upstream != "https://registry.example.test" || current.Download.Concurrency != 7 || current.Enabled {
		t.Fatalf("field patch overwrote unrelated values: %+v", current)
	}
	chunkTTL := cfg.Get().Cache.ChunkTTLHours
	put(`{"cache_patch":{"max_size_gb":80,"index_ttl_seconds":300,"package_ttl_seconds":0}}`)
	if cfg.Get().Cache.ChunkTTLHours != chunkTTL {
		t.Fatal("cache form overwrote chunk retention setting")
	}
	put(`{"upstream_proxy":"http://proxy.test:8080"}`)
	if !cfg.Get().Server.UpstreamProxyEnabled {
		t.Fatal("legacy proxy update did not enable proxy")
	}
	put(`{"upstream_proxy_enabled":false}`)
	if cfg.Get().Server.UpstreamProxy != "http://proxy.test:8080" || cfg.Get().Server.EffectiveUpstreamProxy() != "" {
		t.Fatal("disabling proxy lost its saved address or failed to disable it")
	}
}
