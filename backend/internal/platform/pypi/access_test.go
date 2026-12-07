package pypi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

func TestProbeAccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/simple/pip/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>
<a href="/packages/ab/cd/pip-24.0-py3-none-any.whl">pip-24.0-py3-none-any.whl</a>
</body></html>`))
		case r.URL.Path == "/packages/ab/cd/pip-24.0-py3-none-any.whl":
			_, _ = w.Write([]byte("wheel-bytes"))
		case strings.HasPrefix(r.URL.Path, "/meta/packages/"):
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.PlatformConfig{Upstream: srv.URL + "/simple", FileUpstream: srv.URL, MetadataUpstream: srv.URL + "/meta"}
	checks := (&PyPIPlatform{}).ProbeAccess(platform.AccessProbeEnv{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Cfg:    cfg,
	})
	if len(checks) != 3 {
		t.Fatalf("checks = %+v", checks)
	}
	byName := map[string]platform.AccessProbeCheck{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	if !byName["index_upstream"].OK {
		t.Fatalf("index check = %+v", byName["index_upstream"])
	}
	if !byName["download"].OK || !strings.Contains(byName["download"].Detail, "索引链接") {
		t.Fatalf("download check = %+v", byName["download"])
	}
	if !byName["metadata_upstream"].OK || !strings.Contains(byName["metadata_upstream"].Detail, "PEP 658") {
		t.Fatalf("metadata check = %+v", byName["metadata_upstream"])
	}
}

func TestProbeAccessUpstreamFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	checks := (&PyPIPlatform{}).ProbeAccess(platform.AccessProbeEnv{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Cfg:    config.PlatformConfig{Upstream: srv.URL + "/simple", FileUpstream: srv.URL},
	})
	if len(checks) != 3 {
		t.Fatalf("checks = %+v", checks)
	}
	if checks[0].Name != "index_upstream" || checks[0].OK {
		t.Fatalf("index check = %+v", checks[0])
	}
	if checks[1].OK {
		t.Fatalf("download check = %+v", checks[1])
	}
	if !checks[2].OK || !checks[2].Skipped || !strings.Contains(checks[2].Detail, "metadata") {
		t.Fatalf("metadata check = %+v", checks[2])
	}
}

func TestProbeAccessNoUpstream(t *testing.T) {
	checks := (&PyPIPlatform{}).ProbeAccess(platform.AccessProbeEnv{Ctx: context.Background()})
	if len(checks) != 1 || checks[0].OK || !strings.Contains(checks[0].Detail, "未配置上游") {
		t.Fatalf("checks = %+v", checks)
	}
}

func TestProbeAccessWithoutMetadataUpstream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<a href="/packages/ab/cd/pip-24.0-py3-none-any.whl">wheel</a>`))
	}))
	defer srv.Close()
	checks := (&PyPIPlatform{}).ProbeAccess(platform.AccessProbeEnv{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Cfg:    config.PlatformConfig{Upstream: srv.URL + "/simple", FileUpstream: srv.URL},
	})
	last := checks[len(checks)-1]
	if last.Name != "metadata_upstream" || !last.OK || !last.Skipped {
		t.Fatalf("metadata check = %+v", last)
	}
}

func TestPickFileProbeURLFallbacks(t *testing.T) {
	if got, _ := pickFileProbeURL(nil, "https://up/simple/pip/", ""); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	if got, how := pickFileProbeURL(nil, "https://up/simple/pip/", "https://files.example"); got != "https://files.example/" || how != "文件上游根路径" {
		t.Fatalf("fallback = %q %q", got, how)
	}
	body := []byte(`<a href="/packages/x/y/pkg-1.0.tar.gz">sdist</a>`)
	if got, how := pickFileProbeURL(body, "https://up/simple/pip/", ""); !strings.HasSuffix(got, ".tar.gz") || how != "索引链接" {
		t.Fatalf("sdist = %q %q", got, how)
	}
	// 非 whl/tar.gz/zip 时退回第一个链接
	body = []byte(`<a href="/packages/x/y/pkg.asc">sig</a>`)
	if got, how := pickFileProbeURL(body, "https://up/simple/pip/", ""); !strings.HasSuffix(got, "pkg.asc") || how != "索引链接" {
		t.Fatalf("first link = %q %q", got, how)
	}
}

func TestPickMetadataProbeURL(t *testing.T) {
	if got := pickMetadataProbeURL(nil, "https://up/simple/", "https://meta"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	body := []byte(`<a href="/packages/ab/cd/pip-24.0-py3-none-any.whl">wheel</a>`)
	got := pickMetadataProbeURL(body, "https://up/simple/pip/", "https://meta.example/")
	if got != "https://meta.example/packages/ab/cd/pip-24.0-py3-none-any.whl.metadata" {
		t.Fatalf("metadata url = %q", got)
	}
	// 无 /packages/ 前缀时按目录拼接
	body = []byte(`<a href="https://files.example/whl/pkg-1.0-py3-none-any.whl">wheel</a>`)
	got = pickMetadataProbeURL(body, "https://up/simple/pip/", "https://meta.example")
	if got != "https://meta.example/whl/pkg-1.0-py3-none-any.whl.metadata" {
		t.Fatalf("metadata url fallback = %q", got)
	}
}

func TestNegotiateSimpleIndex(t *testing.T) {
	html := []byte(`<html><body><a href="/packages/x/pkg-1.0.tar.gz#sha256=abc">pkg</a></body></html>`)
	// 非 JSON 请求不做转换
	body, ct := negotiateSimpleIndex(html, "text/html", "text/html", "https://proxy/simple/pkg/")
	if string(body) != string(html) || ct != "text/html" {
		t.Fatalf("non-json accept changed body/ct: %s %s", body, ct)
	}
	// JSON 请求转换 HTML-&gt;JSON
	body, ct = negotiateSimpleIndex(html, "text/html", "application/vnd.pypi.simple.v1+json", "https://proxy/simple/pkg/")
	if !strings.HasPrefix(ct, "application/vnd.pypi.simple.v1+json") || !strings.Contains(string(body), "pkg-1.0.tar.gz") {
		t.Fatalf("json negotiation = %s %s", ct, body)
	}
	// 已经是 JSON 则原样返回并修正 content type
	js := []byte(`{"files":[{"filename":"pkg-1.0.tar.gz","url":"#"}]}`)
	body, ct = negotiateSimpleIndex(js, "application/json", "application/vnd.pypi.simple.v1+json", "https://proxy/simple/pkg/")
	if string(body) != string(js) || ct != "application/vnd.pypi.simple.v1+json" {
		t.Fatalf("json passthrough = %s %s", ct, body)
	}
}

func TestTransformIndexJSONNegotiation(t *testing.T) {
	cfg := config.Config{}
	cfg.Server.PublicHost = "proxy.local"
	out := (&PyPIPlatform{}).TransformIndex(
		[]byte(`<html><body><a href="/packages/x/pkg-1.0.tar.gz">pkg</a></body></html>`),
		"text/html", cfg, "application/vnd.pypi.simple.v1+json", "https://up/simple/pkg/")
	if !strings.Contains(out.ContentType, "json") {
		t.Fatalf("content type = %q", out.ContentType)
	}
	if !strings.Contains(string(out.Body), "proxy.local") && !strings.Contains(string(out.Body), "pkg-1.0.tar.gz") {
		t.Fatalf("body = %s", out.Body)
	}
	if out.ETag == "" {
		t.Fatal("empty etag")
	}
}
