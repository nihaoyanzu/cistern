package goproxy

import (
	"net/http/httptest"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestTextDetection(t *testing.T) {
	p := &GoproxyPlatform{}
	if p.TextDetectPriority() != 90 {
		t.Fatalf("priority = %d", p.TextDetectPriority())
	}
	gomod := `module example.com/demo

go 1.22

require (
	github.com/stretchr/testify v1.9.0
	golang.org/x/sync v0.7.0
)
`
	if !p.LookLikePrefetchText(gomod) {
		t.Fatal("go.mod not recognised")
	}
	res, ok := p.ParsePrefetchText(gomod)
	if !ok || res.Kind != "go_mod" || len(res.Items) != 2 {
		t.Fatalf("go.mod result = %+v ok=%v", res, ok)
	}
	if res.Items[0] != "github.com/stretchr/testify@v1.9.0" && res.Items[1] != "github.com/stretchr/testify@v1.9.0" {
		t.Fatalf("items = %v", res.Items)
	}

	gosum := `github.com/stretchr/testify v1.9.0 h1:abc=
github.com/stretchr/testify v1.9.0/go.mod h1:def=
github.com/davecgh/go-spew v1.1.1 h1:ghi=
`
	if !p.LookLikePrefetchText(gosum) {
		t.Fatal("go.sum not recognised")
	}
	res, ok = p.ParsePrefetchText(gosum)
	if !ok || res.Kind != "go_sum" {
		t.Fatalf("go.sum result = %+v ok=%v", res, ok)
	}

	for name, text := range map[string]string{
		"empty":        "",
		"requirements": "requests==2.0\n",
		"package json": `{"name":"x","dependencies":{"react":"^18"}}`,
	} {
		if p.LookLikePrefetchText(text) {
			t.Errorf("%s recognised as go", name)
		}
		if _, ok := p.ParsePrefetchText(text); ok {
			t.Errorf("%s parsed as go", name)
		}
	}
}

func TestPrefetchOwnership(t *testing.T) {
	p := &GoproxyPlatform{}
	for _, item := range []string{
		"rsc.io/quote@v1.5.2",
		"github.com/stretchr/testify@v1.9.0",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "lodash@4.17.21", "com.google.guava:guava:1", "owner/repo"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
	if p.PrefetchPriority() != 80 {
		t.Fatalf("prefetch priority = %d", p.PrefetchPriority())
	}
}

func TestCapabilities(t *testing.T) {
	p := &GoproxyPlatform{}
	if got := p.DetectIndexContentType("", "", []byte("{\"Version\":\"v1.0.0\"}")); got == "" {
		t.Fatal("empty content type")
	}
	if got := p.DetectIndexContentType("application/json", "", nil); got != "application/json" {
		t.Fatalf("ct = %q", got)
	}
}

func TestRouteVariants(t *testing.T) {
	p := &GoproxyPlatform{}
	cfg := config.PlatformConfig{
		Upstream:         "https://proxy.golang.org",
		FileUpstream:     "https://proxy.golang.org",
		MetadataUpstream: "https://sum.golang.org",
	}
	for _, path := range []string{"/", "/simple/pip", "/o/r/resolve/main/x", "/v2/x", "/sumdb/sum.golang.org/supported"} {
		if m := p.Route(path, cfg); m != nil {
			t.Errorf("Route(%q) = %+v", path, m)
		}
	}
	if m := p.Route("/rsc.io/quote/@v/v1.5.2.zip", cfg); m == nil || m.Strategy != "parallel" || !m.SkipUpstreamHead {
		t.Fatalf("zip route = %+v", m)
	}
	if m := p.Route("/rsc.io/quote/@v/list", cfg); m == nil || !m.IsIndex {
		t.Fatalf("list route = %+v", m)
	}
	if m := p.Route("/sumdb/sum.golang.org/lookup/rsc.io/quote@v1.5.2", cfg); m == nil || !m.IsIndex {
		t.Fatalf("sumdb route = %+v", m)
	}
	// 无 sumdb 上游时不接管
	noSum := config.PlatformConfig{Upstream: "https://proxy.golang.org", FileUpstream: "https://proxy.golang.org"}
	if m := p.Route("/sumdb/sum.golang.org/lookup/x@v1", noSum); m != nil {
		t.Fatalf("sumdb without upstream = %+v", m)
	}
	if m := p.Route("/rsc.io/quote/@v/v1.5.2.zip", config.PlatformConfig{}); m != nil {
		t.Fatalf("missing upstream = %+v", m)
	}
}

func TestTransformIndex(t *testing.T) {
	p := &GoproxyPlatform{}
	cfg := config.Config{Platforms: map[string]config.PlatformConfig{
		"goproxy": {Upstream: "https://proxy.golang.org", FileUpstream: "https://proxy.golang.org"},
	}}
	res := p.TransformIndex([]byte("v1.0.0\nv1.1.0\n"), "text/plain", cfg, "", "")
	if len(res.Body) == 0 || res.ETag == "" {
		t.Fatalf("result = %+v", res)
	}
	_ = httptest.NewRecorder()
}
