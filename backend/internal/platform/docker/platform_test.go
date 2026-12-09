package docker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestTextDetection(t *testing.T) {
	p := &DockerPlatform{}
	if p.TextDetectPriority() != 60 {
		t.Fatalf("priority = %d", p.TextDetectPriority())
	}
	compose := `services:
  web:
    image: nginx:1.27
  db:
    image: postgres:16
`
	if !p.LookLikePrefetchText(compose) {
		t.Fatal("compose not recognised")
	}
	res, ok := p.ParsePrefetchText(compose)
	if !ok || res.Kind != "docker_compose" || len(res.Items) != 2 {
		t.Fatalf("compose result = %+v ok=%v", res, ok)
	}

	images := "nginx:1.27\nlibrary/redis:7\n"
	res, ok = p.ParsePrefetchText(images)
	if !ok || res.Kind != "docker_image" || len(res.Items) != 2 {
		t.Fatalf("image result = %+v ok=%v", res, ok)
	}
	if res.Items[0] != "library/nginx:1.27" {
		t.Fatalf("normalized items = %v", res.Items)
	}

	digest := "alpine@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	res, ok = p.ParsePrefetchText(digest)
	if !ok || len(res.Items) != 1 || !strings.Contains(res.Items[0], "@sha256:") {
		t.Fatalf("digest result = %+v ok=%v", res, ok)
	}

	for name, text := range map[string]string{
		"empty":        "",
		"requirements": "requests==2.0\n",
		"go mod":       "module x\nrequire github.com/a/b v1.0.0\n",
		"pom":          "<project><groupId>a</groupId></project>",
	} {
		if p.LookLikePrefetchText(text) {
			t.Errorf("%s recognised as docker", name)
		}
		if _, ok := p.ParsePrefetchText(text); ok {
			t.Errorf("%s parsed as docker", name)
		}
	}
}

func TestPrefetchOwnership(t *testing.T) {
	p := &DockerPlatform{}
	for _, item := range []string{
		"nginx:1.27",
		"library/redis:7",
		"myorg/app@sha256:abc",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "django", "owner/repo"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
	if p.PrefetchPriority() != 70 {
		t.Fatalf("prefetch priority = %d", p.PrefetchPriority())
	}
}

func TestCapabilities(t *testing.T) {
	p := &DockerPlatform{}
	if got := p.IndexCacheVariant("application/vnd.docker.distribution.manifest.list.v2+json"); got != "list" {
		t.Fatalf("variant = %q", got)
	}
	if got := p.IndexCacheVariant("application/vnd.oci.image.manifest.v1+json"); got != "v2" {
		t.Fatalf("variant = %q", got)
	}
	h := http.Header{}
	p.PrepareIndexHeaders("", h)
	if got := h.Get("Accept"); got == "" {
		t.Fatal("default accept not set")
	}
	h = http.Header{"Accept": {"application/json"}}
	p.PrepareIndexHeaders("", h)
	if got := h.Get("Accept"); got != "application/json" {
		t.Fatalf("accept overwritten = %q", got)
	}

	rec := httptest.NewRecorder()
	p.DecorateIndexHeaders(rec, []byte("body"))
	if got := rec.Header().Get("Docker-Distribution-API-Version"); got != "registry/2.0" {
		t.Fatalf("api version = %q", got)
	}
	if got := rec.Header().Get("Docker-Content-Digest"); !strings.HasPrefix(got, "sha256:") {
		t.Fatalf("digest = %q", got)
	}
	// 空正文时不写 digest
	rec = httptest.NewRecorder()
	rec.Header().Set("Docker-Content-Digest", "old")
	p.DecorateIndexHeaders(rec, nil)
	if got := rec.Header().Get("Docker-Content-Digest"); got != "old" {
		t.Fatalf("digest changed on empty body: %q", got)
	}

	rec = httptest.NewRecorder()
	p.DecoratePackageHeaders(rec)
	if got := rec.Header().Get("Docker-Distribution-API-Version"); got != "registry/2.0" {
		t.Fatalf("package api version = %q", got)
	}

	sum := strings.Repeat("ab", 32)
	key, digest := p.PackageCacheIdentity("/v2/library/nginx/blobs/sha256:"+strings.ToUpper(sum), "", http.Header{}, "default")
	if key != "docker:blob:sha256:"+sum || digest != sum {
		t.Fatalf("blob identity = %q %q", key, digest)
	}
	// 非 sha256 算法不能被当成 sha256 期望值（否则命中/下载会误判哈希不符并删文件）
	key, digest = p.PackageCacheIdentity("/v2/library/nginx/blobs/sha256:abcdef", "", http.Header{}, "default")
	if key != "docker:blob:sha256:abcdef" || digest != "" {
		t.Fatalf("short digest identity = %q %q", key, digest)
	}
	sum512 := strings.Repeat("cd", 64)
	key, digest = p.PackageCacheIdentity("/v2/library/nginx/blobs/sha512:"+sum512, "", http.Header{}, "default")
	if key != "docker:blob:sha512:"+sum512 || !strings.HasPrefix(digest, "sha512-") {
		t.Fatalf("sha512 blob identity = %q %q", key, digest)
	}
	key, digest = p.PackageCacheIdentity("/v2/library/nginx/manifests/latest", "", http.Header{}, "default")
	if key != "default" || digest != "" {
		t.Fatalf("manifest identity = %q %q", key, digest)
	}
}

func TestDetectIndexContentType(t *testing.T) {
	p := &DockerPlatform{}
	if got := p.DetectIndexContentType("application/vnd.docker.distribution.manifest.v2+json", "", nil); !strings.Contains(got, "json") {
		t.Fatalf("ct = %q", got)
	}
	if got := p.DetectIndexContentType("", "", []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json"}`)); !strings.Contains(got, "json") {
		t.Fatalf("body ct = %q", got)
	}
}

func TestFirstListChildDigest(t *testing.T) {
	list := []byte(`{"manifests":[
	  {"digest":"sha256:aaa","mediaType":"application/vnd.docker.distribution.manifest.list.v2+json"},
	  {"digest":"sha256:bbb","mediaType":"application/vnd.oci.image.index.v1+json"},
	  {"digest":"sha256:ccc","mediaType":"application/vnd.docker.distribution.manifest.v2+json"},
	  {"digest":"sha256:ddd","mediaType":"application/vnd.oci.image.manifest.v1+json"}
	]}`)
	if got := firstListChildDigest(list); got != "sha256:ccc" {
		t.Fatalf("child digest = %q", got)
	}
	// 全是 index 时退回第一条
	onlyIndex := []byte(`{"manifests":[{"digest":"sha256:x","mediaType":"application/vnd.oci.image.index.v1+json"}]}`)
	if got := firstListChildDigest(onlyIndex); got != "sha256:x" {
		t.Fatalf("fallback digest = %q", got)
	}
	if got := firstListChildDigest([]byte("bad")); got != "" {
		t.Fatalf("bad json = %q", got)
	}
	if got := firstListChildDigest([]byte(`{"manifests":[]}`)); got != "" {
		t.Fatalf("empty manifests = %q", got)
	}
}

func TestFirstBlobDigest(t *testing.T) {
	manifest := []byte(`{"config":{"digest":"sha256:cfg"},"layers":[{"digest":"sha256:l1"},{"digest":"sha256:l2"}]}`)
	if got := firstBlobDigest(manifest); got != "sha256:l1" {
		t.Fatalf("layer digest = %q", got)
	}
	if got := firstBlobDigest([]byte(`{"config":{"digest":"sha256:cfg"}}`)); got != "sha256:cfg" {
		t.Fatalf("config digest = %q", got)
	}
	if got := firstBlobDigest([]byte(`{"layers":[]}`)); got != "" {
		t.Fatalf("empty digest = %q", got)
	}
	if got := firstBlobDigest([]byte("bad")); got != "" {
		t.Fatalf("bad json digest = %q", got)
	}
}

func TestRouteVariants(t *testing.T) {
	p := &DockerPlatform{}
	cfg := config.PlatformConfig{
		Upstream:     "https://registry-1.docker.io",
		FileUpstream: "https://production.cloudflare.docker.com",
	}
	for _, path := range []string{"/", "/simple/pip", "/o/r/resolve/main/x", "/@v/v1.0.0.zip"} {
		if m := p.Route(path, cfg); m != nil {
			t.Errorf("Route(%q) = %+v", path, m)
		}
	}
	if m := p.Route("/v2/library/nginx/manifests/latest", cfg); m == nil || m.Strategy != "proxy" {
		t.Fatalf("manifest route = %+v", m)
	}
	if m := p.Route("/v2/library/nginx/blobs/sha256:abc", cfg); m == nil || m.Strategy != "parallel" {
		t.Fatalf("blob route = %+v", m)
	}
	if m := p.Route("/v2/library/nginx/manifests/latest", config.PlatformConfig{}); m != nil {
		t.Fatalf("missing upstream = %+v", m)
	}
}

func TestExpectedIndexDigest(t *testing.T) {
	hexSum := strings.Repeat("ab", 32)
	p := &DockerPlatform{}
	if got := p.ExpectedIndexDigest("/v2/library/nginx/manifests/sha256:"+hexSum, "", nil); got != hexSum {
		t.Fatalf("path digest = %q, want %q", got, hexSum)
	}
	header := http.Header{}
	header.Set("Docker-Content-Digest", "sha256:"+hexSum)
	if got := p.ExpectedIndexDigest("/v2/library/nginx/manifests/latest", "", header); got != hexSum {
		t.Fatalf("header digest = %q, want %q", got, hexSum)
	}
	if got := p.ExpectedIndexDigest("/v2/library/nginx/manifests/latest", "", nil); got != "" {
		t.Fatalf("tag without digest = %q, want empty", got)
	}
	if got := p.ExpectedIndexDigest("/v2/library/nginx/manifests/sha256:short", "", nil); got != "" {
		t.Fatalf("invalid digest = %q, want empty", got)
	}
}
