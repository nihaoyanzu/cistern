package npm

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestTextDetection(t *testing.T) {
	p := &NPMPlatform{}
	if p.TextDetectPriority() != 100 {
		t.Fatalf("priority = %d", p.TextDetectPriority())
	}
	positives := map[string]string{
		"package.json": `{"name":"x","dependencies":{"react":"^18.0.0"}}`,
		"lockfile":     `{"lockfileVersion":3,"packages":{"node_modules/a":{"version":"1.0.0","resolved":"https://r/a-1.0.0.tgz"}}}`,
		"pnpm":         "lockfileVersion: 9.0\npackages:\n  lodash@4.17.21:\n    resolution: {integrity: sha512-x}\n",
		"yarn":         "# yarn lockfile v1\n\nlodash@^4.17.21:\n  version \"4.17.21\"\n  resolved \"https://r/l.tgz\"\n",
	}
	for name, text := range positives {
		if !p.LookLikePrefetchText(text) {
			t.Errorf("%s: LookLikePrefetchText = false", name)
		}
		res, ok := p.ParsePrefetchText(text)
		if !ok || len(res.Items) == 0 || res.Kind == "" {
			t.Errorf("%s: ParsePrefetchText = %+v ok=%v", name, res, ok)
		}
	}
	for name, text := range map[string]string{
		"empty":        "",
		"requirements": "requests==2.0\n",
		"go mod":       "module x\nrequire github.com/a/b v1.0.0\n",
	} {
		if p.LookLikePrefetchText(text) {
			t.Errorf("%s: LookLikePrefetchText = true", name)
		}
		if _, ok := p.ParsePrefetchText(text); ok {
			t.Errorf("%s: ParsePrefetchText = true", name)
		}
	}
	// 识别但解析不出条目时 ok=false，并带 skipped/kind
	res, ok := p.ParsePrefetchText(`{"name":"x","dependencies":{"a":"file:../a"}}`)
	if ok || res.Kind != "npm_package_json" || len(res.Skipped) == 0 {
		t.Fatalf("unparsable package.json = %+v ok=%v", res, ok)
	}
}

func TestOwnsPrefetchItem(t *testing.T) {
	p := &NPMPlatform{}
	for _, item := range []string{
		"lodash@4.17.21",
		"@vue/cli@5.0.8",
		"https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz",
		"https://cdn.example/@scope/pkg/-/pkg-1.0.0.tgz",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "lodash", "pom.xml", "rsc.io/quote@v1.0.0"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
	if p.PrefetchPriority() != 60 {
		t.Fatalf("prefetch priority = %d", p.PrefetchPriority())
	}
}

func TestCapabilities(t *testing.T) {
	p := &NPMPlatform{}
	if got := p.IndexCacheVariant("application/vnd.npm.install-v1+json"); got != "abbrev" {
		t.Fatalf("variant = %q", got)
	}
	if got := p.IndexCacheVariant("application/json"); got != "full" {
		t.Fatalf("variant = %q", got)
	}
	h := http.Header{}
	p.PrepareIndexHeaders("application/vnd.npm.install-v1+json", h)
	if got := h.Get("Accept"); got != "application/vnd.npm.install-v1+json" {
		t.Fatalf("accept = %q", got)
	}
	// 客户端未请求 abbreviated 时回落为完整 JSON
	h = http.Header{}
	p.PrepareIndexHeaders("application/json", h)
	if got := h.Get("Accept"); got != "application/json" {
		t.Fatalf("fallback accept = %q", got)
	}
	// 已有 Accept 头时不覆盖
	h = http.Header{"Accept": {"application/vnd.custom+json"}}
	p.PrepareIndexHeaders("", h)
	if got := h.Get("Accept"); got != "application/vnd.custom+json" {
		t.Fatalf("accept overwritten = %q", got)
	}
	if got := p.DetectIndexContentType("", "application/vnd.npm.install-v1+json", []byte(`{}`)); got != "application/vnd.npm.install-v1+json" {
		t.Fatalf("ct = %q", got)
	}
}

func TestTransformIndex(t *testing.T) {
	p := &NPMPlatform{}
	cfg := config.Config{
		Server: config.ServerConfig{PublicHost: "mirror.local:8081"},
		Platforms: map[string]config.PlatformConfig{
			"npm": {Upstream: "https://registry.npmjs.org", FileUpstream: "https://cdn.npmmirror.com"},
		},
	}
	body := []byte(`{"name":"x","versions":{"1.0.0":{"dist":{"tarball":"https://registry.npmjs.org/x/-/x-1.0.0.tgz"}}}}`)
	res := p.TransformIndex(body, "application/json", cfg, "application/json", "https://registry.npmjs.org/x")
	if res.ETag == "" || res.ContentType != "application/json" {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(string(res.Body), "http://mirror.local:8081/x/-/x-1.0.0.tgz") {
		t.Fatalf("body not rewritten: %s", res.Body)
	}
}

func TestPickNPMTarball(t *testing.T) {
	packument := []byte(`{"dist-tags":{"latest":"2.0.0"},"versions":{
	  "1.0.0":{"dist":{"tarball":"https://r/x-1.0.0.tgz"}},
	  "2.0.0":{"dist":{"tarball":"https://r/x-2.0.0.tgz"}}
	}}`)
	if got := pickNPMTarball(packument, "https://r", "x"); got != "https://r/x-2.0.0.tgz" {
		t.Fatalf("latest tarball = %q", got)
	}
	// 无 dist-tags 时回退到任意版本
	packument = []byte(`{"versions":{"1.0.0":{"dist":{"tarball":"https://r/x-1.0.0.tgz"}}}}`)
	if got := pickNPMTarball(packument, "https://r", "x"); got != "https://r/x-1.0.0.tgz" {
		t.Fatalf("fallback version tarball = %q", got)
	}
	// 无可用 tarball / 非法 JSON → 经典路径
	fallback := "https://r/x/-/x-2.1.3.tgz"
	for _, doc := range []string{"", "not json", `{"dist-tags":{"latest":"9.9.9"},"versions":{}}`} {
		if got := pickNPMTarball([]byte(doc), "https://r", "x"); got != fallback {
			t.Errorf("pickNPMTarball(%q) = %q, want %q", doc, got, fallback)
		}
	}
	if got := fallbackNPMTarball("https://r/", "x"); got != fallback {
		t.Fatalf("fallbackNPMTarball = %q", got)
	}
}

func TestRouteVariants(t *testing.T) {
	p := &NPMPlatform{}
	cfg := config.PlatformConfig{Upstream: "https://registry.npmjs.org", FileUpstream: "https://cdn.example"}
	for _, path := range []string{"/", "/health", "/simple/pip", "/packages/x", "/api/foo", "/v2/x", "/sumdb/x", "/maven2/a", "/o/r/resolve/main/x", "/github.com/a/b/@v/v1.0.0.zip"} {
		if m := p.Route(path, cfg); m != nil {
			t.Errorf("Route(%q) = %+v", path, m)
		}
	}
	m := p.Route("/lodash", cfg)
	if m == nil || !m.IsIndex || !m.SmallFileBoost || m.Strategy != "proxy" || !m.ReadOnly {
		t.Fatalf("packument match = %+v", m)
	}
	// 上游缺失
	if m := p.Route("/lodash", config.PlatformConfig{}); m != nil {
		t.Fatalf("missing upstream = %+v", m)
	}
}
