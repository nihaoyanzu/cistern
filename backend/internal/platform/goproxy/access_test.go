package goproxy

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

func TestNameAndTransformIndexVariants(t *testing.T) {
	p := &GoproxyPlatform{}
	if p.Name() != "goproxy" {
		t.Fatalf("Name = %q", p.Name())
	}
	body := []byte("v1.0.0\nv1.1.0\n")
	res := p.TransformIndex(body, "text/plain", config.Config{}, "", "https://proxy.golang.org/rsc.io/quote/@v/list")
	if !bytes.Equal(res.Body, body) || res.ETag == "" || res.ContentType == "" {
		t.Fatalf("result = %+v", res)
	}
	// 相对 pageURL 不触发路径解析
	res = p.TransformIndex(body, "", config.Config{}, "", "/rsc.io/quote/@v/list")
	if res.ContentType == "" {
		t.Fatal("empty content type")
	}
	// 完整 URL 无 path
	res = p.TransformIndex([]byte(`{"Version":"v1"}`), "application/json", config.Config{}, "", "https://proxy.golang.org")
	if res.ContentType != "application/json" {
		t.Fatalf("content type = %q", res.ContentType)
	}
}

func TestTryLocalProbe(t *testing.T) {
	p := &GoproxyPlatform{}
	cfg := config.Config{Platforms: map[string]config.PlatformConfig{
		"goproxy": {Enabled: true, Upstream: "https://proxy.golang.org", FileUpstream: "https://proxy.golang.org"},
	}}
	cases := []struct {
		method, path string
		want         bool
		status       int
	}{
		{http.MethodGet, "/sumdb/sum.golang.org/supported", true, http.StatusOK},
		{http.MethodHead, "/sumdb/sum.golang.org/supported", true, http.StatusOK},
		{http.MethodPost, "/sumdb/sum.golang.org/supported", true, http.StatusMethodNotAllowed},
		{http.MethodGet, "/rsc.io/quote/@v/list", false, 0},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		got := p.TryLocalProbe(rec, httptest.NewRequest(c.method, c.path, nil), cfg)
		if got != c.want {
			t.Errorf("%s %s: handled = %v, want %v", c.method, c.path, got, c.want)
		}
		if got && rec.Code != c.status {
			t.Errorf("%s %s: status = %d, want %d", c.method, c.path, rec.Code, c.status)
		}
	}
	disabled := config.Config{Platforms: map[string]config.PlatformConfig{
		"goproxy": {Enabled: false},
	}}
	if p.TryLocalProbe(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/sumdb/sum.golang.org/supported", nil), disabled) {
		t.Fatal("disabled platform handled probe")
	}
}

func TestProbeAccess(t *testing.T) {
	p := &GoproxyPlatform{}
	checks := p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: http.DefaultClient})
	if len(checks) != 1 || checks[0].OK || !strings.Contains(checks[0].Detail, "未配置上游") {
		t.Fatalf("empty upstream = %+v", checks)
	}

	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(bytes.Repeat([]byte("z"), 1024))
	}))
	defer srv.Close()
	checks = p.ProbeAccess(platform.AccessProbeEnv{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Cfg:    config.PlatformConfig{Upstream: srv.URL},
	})
	if len(checks) != 1 || !checks[0].OK {
		t.Fatalf("checks = %+v", checks)
	}
	if path != "/rsc.io/quote/@v/v1.5.2.zip" {
		t.Fatalf("probed path = %q", path)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusNotFound)
	}))
	defer bad.Close()
	checks = p.ProbeAccess(platform.AccessProbeEnv{
		Ctx:    context.Background(),
		Client: bad.Client(),
		Cfg:    config.PlatformConfig{Upstream: bad.URL},
	})
	if len(checks) != 1 || checks[0].OK {
		t.Fatalf("404 checks = %+v", checks)
	}
}
