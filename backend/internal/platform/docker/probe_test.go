package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

func TestNameAndTransformIndex(t *testing.T) {
	p := &DockerPlatform{}
	if p.Name() != "docker" {
		t.Fatalf("Name = %q", p.Name())
	}
	body := []byte(`{"mediaType":"application/vnd.oci.image.index.v1+json"}`)
	res := p.TransformIndex(body, "application/vnd.oci.image.index.v1+json", config.Config{}, "", "")
	if !bytes.Equal(res.Body, body) || res.ETag == "" || res.ContentType == "" {
		t.Fatalf("result = %+v", res)
	}
	if res.ContentType != "application/vnd.oci.image.index.v1+json" {
		t.Fatalf("content type = %q", res.ContentType)
	}
}

func TestTryLocalProbe(t *testing.T) {
	p := &DockerPlatform{}
	cfg := config.Config{Platforms: map[string]config.PlatformConfig{
		"docker": {Enabled: true, Upstream: "https://registry-1.docker.io"},
	}}
	cases := []struct {
		method, path string
		want         bool
		status       int
	}{
		{http.MethodGet, "/v2/", true, http.StatusOK},
		{http.MethodHead, "/v2/", true, http.StatusOK},
		{http.MethodPost, "/v2/", true, http.StatusMethodNotAllowed},
		{http.MethodGet, "/v2", true, http.StatusOK},
		{http.MethodGet, "/v2/library/nginx/manifests/latest", false, 0},
		{http.MethodGet, "/not-v2", false, 0},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(c.method, c.path, nil)
		got := p.TryLocalProbe(rec, req, cfg)
		if got != c.want {
			t.Errorf("%s %s: handled = %v, want %v", c.method, c.path, got, c.want)
		}
		if got && rec.Code != c.status {
			t.Errorf("%s %s: status = %d, want %d", c.method, c.path, rec.Code, c.status)
		}
		if got && c.status == http.StatusOK {
			if rec.Header().Get("Docker-Distribution-API-Version") != "registry/2.0" {
				t.Errorf("%s %s: missing api version header", c.method, c.path)
			}
		}
	}

	disabled := config.Config{Platforms: map[string]config.PlatformConfig{
		"docker": {Enabled: false, Upstream: "https://registry-1.docker.io"},
	}}
	rec := httptest.NewRecorder()
	if p.TryLocalProbe(rec, httptest.NewRequest(http.MethodGet, "/v2/", nil), disabled) {
		t.Fatal("disabled platform handled probe")
	}
	rec = httptest.NewRecorder()
	if p.TryLocalProbe(rec, httptest.NewRequest(http.MethodGet, "/v2/", nil), config.Config{}) {
		t.Fatal("missing platform handled probe")
	}
}

func TestUpstreamAuthInjectAndInvalidate(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.URL.Path != "/token" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("scope") != "repository:library/nginx:pull" {
			t.Errorf("scope = %q", r.URL.Query().Get("scope"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok"})
	}))
	defer srv.Close()

	p := &DockerPlatform{}
	cfg := config.Config{Platforms: map[string]config.PlatformConfig{
		"docker": {Enabled: true, Upstream: "https://registry.example.com"},
	}}

	// 尚无 realm：匿名试探，不预注入
	headers := http.Header{}
	if err := p.InjectUpstreamAuth(context.Background(), headers, cfg, "/v2/library/nginx/manifests/latest"); err != nil {
		t.Fatalf("InjectUpstreamAuth: %v", err)
	}
	if headers.Get("Authorization") != "" {
		t.Fatal("auth injected without realm")
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Fatal("token endpoint contacted without realm")
	}

	// 从 challenge 学到 realm 后可换票注入
	challenge := http.Header{"Www-Authenticate": {`Bearer realm="` + srv.URL + `/token",service="registry.example.com"`}}
	p.InvalidateUpstreamAuth(cfg, "/v2/library/nginx/manifests/latest", challenge)
	if err := p.InjectUpstreamAuth(context.Background(), headers, cfg, "/v2/library/nginx/blobs/sha256:abc"); err != nil {
		t.Fatalf("InjectUpstreamAuth after challenge: %v", err)
	}
	if headers.Get("Authorization") != "Bearer tok" {
		t.Fatalf("authorization = %q", headers.Get("Authorization"))
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("token hits = %d", hits)
	}

	// 后续 401（无 challenge）按 repo 清票，下次重新换票
	p.InvalidateUpstreamAuth(cfg, "/v2/library/nginx/manifests/latest", nil)
	headers = http.Header{}
	if err := p.InjectUpstreamAuth(context.Background(), headers, cfg, "/v2/library/nginx/manifests/latest"); err != nil {
		t.Fatalf("InjectUpstreamAuth after invalidate: %v", err)
	}
	if atomic.LoadInt32(&hits) != 2 || headers.Get("Authorization") != "Bearer tok" {
		t.Fatalf("hits = %d authorization = %q", hits, headers.Get("Authorization"))
	}

	// 非 registry 路径不注入
	headers = http.Header{}
	if err := p.InjectUpstreamAuth(context.Background(), headers, cfg, "/simple/pip/"); err != nil {
		t.Fatalf("non-registry path: %v", err)
	}
	if headers.Get("Authorization") != "" {
		t.Fatal("auth injected for non-registry path")
	}
}

func TestProbeAccessSuccess(t *testing.T) {
	list := `{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[
	  {"digest":"sha256:child","mediaType":"application/vnd.oci.image.manifest.v1+json","platform":{"os":"linux","architecture":"amd64"}}
	]}`
	child := `{"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":"sha256:cfg"},"layers":[{"digest":"sha256:layer"}]}`
	var blobs int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/library/hello-world/manifests/latest":
			_, _ = w.Write([]byte(list))
		case r.URL.Path == "/v2/library/hello-world/manifests/sha256:child":
			_, _ = w.Write([]byte(child))
		case strings.HasPrefix(r.URL.Path, "/v2/library/hello-world/blobs/"):
			atomic.AddInt32(&blobs, 1)
			if r.Header.Get("Range") != "" {
				w.Header().Set("Content-Range", "bytes 0-8191/100000")
				w.WriteHeader(http.StatusPartialContent)
			}
			_, _ = w.Write(bytes.Repeat([]byte("x"), 4096))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := &DockerPlatform{}
	checks := p.ProbeAccess(platform.AccessProbeEnv{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Cfg:    config.PlatformConfig{Upstream: srv.URL},
	})
	if len(checks) != 2 {
		t.Fatalf("checks = %+v", checks)
	}
	if checks[0].Name != "manifest" || !checks[0].OK {
		t.Fatalf("manifest check = %+v", checks[0])
	}
	if checks[1].Name != "download" || !checks[1].OK {
		t.Fatalf("download check = %+v", checks[1])
	}
	if atomic.LoadInt32(&blobs) == 0 {
		t.Fatal("blob endpoint not probed")
	}
}

func TestProbeAccessFailures(t *testing.T) {
	p := &DockerPlatform{}
	checks := p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: http.DefaultClient, Cfg: config.PlatformConfig{}})
	if len(checks) != 1 || checks[0].OK || !strings.Contains(checks[0].Detail, "未配置上游") {
		t.Fatalf("empty upstream = %+v", checks)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/library/hello-world/manifests/latest" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	checks = p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: srv.Client(), Cfg: config.PlatformConfig{Upstream: srv.URL}})
	if len(checks) != 1 || checks[0].OK || !strings.Contains(checks[0].Detail, "HTTP 500") {
		t.Fatalf("500 = %+v", checks)
	}

	// 401 无 challenge
	noAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer noAuth.Close()
	checks = p.ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background(), Client: noAuth.Client(), Cfg: config.PlatformConfig{Upstream: noAuth.URL}})
	if len(checks) != 1 || checks[0].OK {
		t.Fatalf("401 = %+v", checks)
	}
}

func TestProbeAccessWithBearerChallenge(t *testing.T) {
	manifest := `{"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":"sha256:cfg"},"layers":[{"digest":"sha256:layer"}]}`
	var tokenURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			_, _ = w.Write([]byte(`{"token":"tok"}`))
		case r.URL.Path == "/v2/library/hello-world/manifests/latest":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+tokenURL+`",service="registry"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(manifest))
		case strings.HasPrefix(r.URL.Path, "/v2/library/hello-world/blobs/"):
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(bytes.Repeat([]byte("y"), 2048))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tokenURL = srv.URL + "/token"

	p := &DockerPlatform{}
	checks := p.ProbeAccess(platform.AccessProbeEnv{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Cfg:    config.PlatformConfig{Upstream: srv.URL},
	})
	if len(checks) != 2 || !checks[0].OK || !checks[1].OK {
		t.Fatalf("checks = %+v", checks)
	}
}
