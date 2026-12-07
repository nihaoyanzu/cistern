package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

func newProbeServer(t *testing.T, handler http.HandlerFunc) *Server {
	t.Helper()
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)

	cfg, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfg.Close() })
	if err := cfg.Update(func(c *config.Config) {
		c.Platforms["pypi"] = config.PlatformConfig{
			Enabled:  true,
			Upstream: upstream.URL,
		}
	}); err != nil {
		t.Fatal(err)
	}

	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	engine := downloader.New(manager, ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 4, MaxConnections: 4}, 0.3), "", nil, nil, nil)
	return &Server{cfg: cfg, cache: manager, dl: engine}
}

// 索引尚未就绪（首次拉取可能要很久）时，搜索应通过单包探测立刻返回结果，
// 否则用户在「索引拉取中」期间完全搜不到任何包。
func TestProbePackageExistsFallsBackToSingleIndex(t *testing.T) {
	var requested string
	server := newProbeServer(t, func(w http.ResponseWriter, r *http.Request) {
		requested = r.URL.Path
		_, _ = w.Write([]byte(`<html><body><a href="../../packages/ab/cd/requests-2.32.0-py3-none-any.whl">x</a></body></html>`))
	})

	name, ok := server.probePackageExists(context.Background(), "requests")
	if !ok || name != "requests" {
		t.Fatalf("probe = %q/%v, want requests/true", name, ok)
	}
	if requested != "/simple/requests/" {
		t.Fatalf("probed %q, want /simple/requests/", requested)
	}
}

func TestProbePackageExistsRejectsEmptyIndex(t *testing.T) {
	server := newProbeServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><h1>Links for nope</h1></body></html>`))
	})
	if name, ok := server.probePackageExists(context.Background(), "nope"); ok {
		t.Fatalf("probe accepted empty index as %q", name)
	}
}
