package docker

import (
	"strings"
	"testing"
)

func TestPathParsing(t *testing.T) {
	const dig = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	repo, digest, ok := ParseBlobPath("/v2/library/ubuntu/blobs/" + dig)
	if !ok || repo != "library/ubuntu" || digest != dig {
		t.Fatalf("ParseBlobPath = %q %q %v", repo, digest, ok)
	}
	// digest 大小写统一
	_, digest, ok = ParseBlobPath("/v2/library/ubuntu/blobs/sha256:ABCDEF")
	if !ok || digest != "sha256:abcdef" {
		t.Fatalf("digest normalization = %q", digest)
	}
	for _, p := range []string{
		"/v2/library/ubuntu/blobs/sha256:xyz",
		"/v2/library/ubuntu/blobs/md5:abc",
		"/v2/library/ubuntu/blobs/",
		"/v2",
	} {
		if _, _, ok := ParseBlobPath(p); ok {
			t.Errorf("ParseBlobPath(%q) accepted", p)
		}
	}
	if !IsBlobPath("/v2/a/b/blobs/" + dig) {
		t.Fatal("IsBlobPath false for valid blob")
	}

	repo, ref, ok := ParseManifestPath("/v2/library/ubuntu/manifests/latest")
	if !ok || repo != "library/ubuntu" || ref != "latest" {
		t.Fatalf("ParseManifestPath = %q %q %v", repo, ref, ok)
	}
	_, ref, ok = ParseManifestPath("/v2/library/ubuntu/manifests/sha256:abc123")
	if !ok || ref != "sha256:abc123" {
		t.Fatalf("digest manifest ref = %q", ref)
	}
	if _, _, ok := ParseManifestPath("/v2/library/ubuntu/manifests/a/b"); ok {
		t.Fatal("nested reference accepted")
	}

	if !IsV2Root("/v2") || !IsV2Root("/v2/") || IsV2Root("/v2/foo") {
		t.Fatal("IsV2Root misbehaves")
	}
	if !IsRegistryPath("/v2/foo/bar") || IsRegistryPath("/v2") || IsRegistryPath("/foo") {
		t.Fatal("IsRegistryPath misbehaves")
	}
	if !IsDockerBlobURL("https://registry-1.docker.io/v2/library/ubuntu/blobs/" + dig) {
		t.Fatal("IsDockerBlobURL false")
	}
	if IsDockerBlobURL("https://example.com/foo") {
		t.Fatal("IsDockerBlobURL accepted unrelated URL")
	}
}

func TestManifestAcceptVariant(t *testing.T) {
	cases := map[string]string{
		"application/vnd.docker.distribution.manifest.list.v2+json": "list",
		"application/vnd.oci.image.index.v1+json":                   "list",
		"application/vnd.docker.distribution.manifest.v2+json":      "v2",
		"application/vnd.oci.image.manifest.v1+json":                "v2",
		"application/vnd.docker.distribution.manifest.v1+json":      "v1",
		"":    "default",
		"*/*": "default",
		"APPLICATION/VND.DOCKER.DISTRIBUTION.MANIFEST.LIST.V2+JSON": "list",
	}
	for in, want := range cases {
		if got := ManifestAcceptVariant(in); got != want {
			t.Errorf("ManifestAcceptVariant(%q) = %q, want %q", in, got, want)
		}
	}
	if DefaultManifestAccept() == "" {
		t.Fatal("empty default accept")
	}
}

func TestCacheKeys(t *testing.T) {
	a := ManifestCacheKey("https://reg/v2/x/manifests/latest", "list")
	b := ManifestCacheKey("https://reg/v2/x/manifests/latest", "v2")
	if a == b {
		t.Fatal("accept variants share a cache key")
	}
	if a != ManifestCacheKey("https://reg/v2/x/manifests/latest", "list") {
		t.Fatal("manifest key not stable")
	}
	if !strings.HasPrefix(a, "docker:index:") {
		t.Fatalf("manifest key = %q", a)
	}
	if got := BlobCacheKey("SHA256:ABC"); got != "docker:blob:sha256:abc" {
		t.Fatalf("BlobCacheKey = %q", got)
	}
}

func TestNormalizeRepo(t *testing.T) {
	cases := map[string]string{
		"nginx":           "library/nginx",
		" library/nginx ": "library/nginx",
		"library/nginx":   "library/nginx",
		"myorg/app":       "myorg/app",
		"/nginx/":         "library/nginx",
		"":                "",
	}
	for in, want := range cases {
		if got := NormalizeRepo(in); got != want {
			t.Errorf("NormalizeRepo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseImageRef(t *testing.T) {
	cases := []struct {
		raw, repo, tag string
		ok             bool
	}{
		{"nginx:1.27", "library/nginx", "1.27", true},
		{"library/redis:7", "library/redis", "7", true},
		{"docker.io/nginx:1.27", "library/nginx", "1.27", true},
		{"index.docker.io/myorg/app:latest", "myorg/app", "latest", true},
		{"alpine@sha256:abc", "library/alpine", "sha256:abc", true},
		{"myorg/app@sha256:deadbeef", "myorg/app", "sha256:deadbeef", true},
		// 裸包名不能默认 :latest，否则 requirements.txt 会被当成镜像列表
		{"django", "", "", false},
		{"cryptography", "", "", false},
		{"# comment", "", "", false},
		{"", "", "", false},
		{"https://registry/x:1", "", "", false},
		{"example.com/foo:1", "", "", false},
		{"nginx:", "", "", false},
	}
	for _, c := range cases {
		ref, ok := ParseImageRef(c.raw)
		if ok != c.ok || (ok && (ref.Repo != c.repo || ref.Tag != c.tag)) {
			t.Errorf("ParseImageRef(%q) = %+v %v, want repo=%q tag=%q ok=%v", c.raw, ref, ok, c.repo, c.tag, c.ok)
		}
	}
}

func TestParseImageList(t *testing.T) {
	text := "nginx:1.27\n# comment\n\nlibrary/redis:7\nnginx:1.27\ndjango\n"
	refs, skipped := ParseImageList(text)
	if len(refs) != 2 {
		t.Fatalf("refs = %+v", refs)
	}
	if refs[0].Repo != "library/nginx" || refs[1].Repo != "library/redis" {
		t.Fatalf("refs = %+v", refs)
	}
	if len(skipped) != 1 || skipped[0] != "django" {
		t.Fatalf("skipped = %v", skipped)
	}

	if !LookLikeImageList("nginx:1.27\nredis:7") {
		t.Fatal("image list not recognised")
	}
	if LookLikeImageList("django\nflask") {
		t.Fatal("bare package names recognised as image list")
	}
	if LookLikeImageList(`{"lockfileVersion": 3}`) {
		t.Fatal("lockfile recognised as image list")
	}
}

func TestParseBearerChallenge(t *testing.T) {
	h := map[string][]string{
		"WWW-Authenticate": {
			`Basic realm="x"`,
			`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/ubuntu:pull"`,
		},
	}
	c, ok := ParseBearerChallenge(h)
	if !ok || c.Realm != "https://auth.docker.io/token" || c.Service != "registry.docker.io" || c.Scope != "repository:library/ubuntu:pull" {
		t.Fatalf("challenge = %+v %v", c, ok)
	}

	// 小写 header key
	c, ok = ParseBearerChallenge(map[string][]string{
		"Www-Authenticate": {`Bearer realm="r",service="s"`},
	})
	if !ok || c.Realm != "r" || c.Service != "s" || c.Scope != "" {
		t.Fatalf("lowercase header challenge = %+v %v", c, ok)
	}

	// 单引号 / 逗号在引号内
	c, ok = ParseBearerChallenge(map[string][]string{
		"WWW-Authenticate": {`Bearer realm='r',scope="a,b"`},
	})
	if !ok || c.Scope != "a,b" {
		t.Fatalf("quoted comma challenge = %+v %v", c, ok)
	}

	for _, hdr := range []string{"", "Basic realm=\"x\"", "Bearer service=\"s\""} {
		if _, ok := ParseBearerChallenge(map[string][]string{"WWW-Authenticate": {hdr}}); ok {
			t.Errorf("accepted invalid challenge %q", hdr)
		}
	}
	if _, ok := ParseBearerChallenge(nil); ok {
		t.Fatal("nil header accepted")
	}
}

func TestIsReferrersPath(t *testing.T) {
	if !IsReferrersPath("/v2/library/hello-world/referrers/sha256:abc") {
		t.Fatal("referrers path not recognized")
	}
	if IsReferrersPath("/v2/library/hello-world/manifests/latest") {
		t.Fatal("manifest path misdetected as referrers")
	}
	if IsReferrersPath("/v2/library/hello-world/blobs/sha256:abc") {
		t.Fatal("blob path misdetected as referrers")
	}
}
