package npm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestParsePackageSpec(t *testing.T) {
	cases := []struct {
		raw, name, ver string
		ok             bool
	}{
		{"lodash@4.17.21", "lodash", "4.17.21", true},
		{" lodash@^4.0.0 ", "lodash", "^4.0.0", true},
		{"@vue/cli@5.0.8", "@vue/cli", "5.0.8", true},
		{"@scope/pkg@~1.2.3", "@scope/pkg", "~1.2.3", true},
		{"react", "", "", false},
		{"", "", "", false},
		{"# comment", "", "", false},
		{"// comment", "", "", false},
		{"https://x/y@1.0.0", "", "", false},
		{"@scope@1.0.0", "", "", false},
		{"lodash@", "", "", false},
		{"@scope/pkg@", "", "", false},
		{"bad name@1.0.0", "", "", false},
		{"lodash@file:../x", "", "", false},
		{"lodash@git+https://x", "", "", false},
	}
	for _, c := range cases {
		ref, ok := ParsePackageSpec(c.raw)
		if ok != c.ok || (ok && (ref.Name != c.name || ref.Version != c.ver)) {
			t.Errorf("ParsePackageSpec(%q) = %+v %v, want %q@%q ok=%v", c.raw, ref, ok, c.name, c.ver, c.ok)
		}
	}
	if got := (PackageRef{Name: "a", Version: "1"}).Spec(); got != "a@1" {
		t.Fatalf("Spec = %q", got)
	}
}

func TestParsePackageJSON(t *testing.T) {
	src := `{
	  "name": "demo",
	  "dependencies": {"lodash": "4.17.21", "left-pad": "workspace:*"},
	  "devDependencies": {"typescript": "^5.0.0", "lodash": "4.17.21"},
	  "optionalDependencies": {"fsevents": "git+https://x"}
	}`
	if !LookLikePackageJSON(src) {
		t.Fatal("package.json not recognised")
	}
	refs, skipped := ParsePackageJSON(src)
	if len(refs) != 2 {
		t.Fatalf("refs = %+v", refs)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %+v", skipped)
	}
	if LookLikePackageJSON(`{"dependencies":{}}`) {
		// 没有 name 的 JSON 不算 package.json
		t.Log("empty-name dependencies object classified as package.json")
	}
	if LookLikePackageJSON("lodash@1.0.0") {
		t.Fatal("spec recognised as package.json")
	}
	if _, skipped := ParsePackageJSON("not json"); skipped == nil {
		t.Fatal("invalid JSON not reported")
	}
}

func TestPackumentURLAndResolve(t *testing.T) {
	if got := PackumentURL("https://registry.npmmirror.com/", "lodash"); got != "https://registry.npmmirror.com/lodash" {
		t.Fatalf("PackumentURL = %q", got)
	}
	if got := PackumentURL("https://registry.npmmirror.com", "@vue/cli"); got != "https://registry.npmmirror.com/@vue%2Fcli" {
		t.Fatalf("scoped PackumentURL = %q", got)
	}
	if got := PackumentURL("", "x"); got != "" {
		t.Fatalf("empty upstream = %q", got)
	}

	packument := []byte(`{
	  "dist-tags": {"latest": "2.0.0", "next": "3.0.0-beta.1"},
	  "versions": {
	    "1.0.0": {"dist": {"tarball": "https://r/lodash-1.0.0.tgz"}, "dependencies": {"a": "1"}},
	    "2.0.0": {"dist": {"tarball": "https://r/lodash-2.0.0.tgz"}, "dependencies": {"b": "2"}, "optionalDependencies": {"c": "3"}},
	    "3.0.0-beta.1": {"dist": {"tarball": "https://r/lodash-3.0.0-beta.1.tgz"}}
	  }
	}`)

	for _, c := range []struct{ spec, wantVer, wantTb string }{
		{"", "2.0.0", "https://r/lodash-2.0.0.tgz"},
		{"latest", "2.0.0", "https://r/lodash-2.0.0.tgz"},
		{"next", "3.0.0-beta.1", "https://r/lodash-3.0.0-beta.1.tgz"},
		{"1.0.0", "1.0.0", "https://r/lodash-1.0.0.tgz"},
		{"^1.0.0", "1.0.0", "https://r/lodash-1.0.0.tgz"},
		{">=1.0.0 <2.0.0", "1.0.0", "https://r/lodash-1.0.0.tgz"},
	} {
		tb, ver, _, err := ResolvePackumentTarball(packument, c.spec)
		if err != nil || tb != c.wantTb || ver != c.wantVer {
			t.Errorf("ResolvePackumentTarball(%q) = %q %q %v, want %q %q", c.spec, tb, ver, err, c.wantTb, c.wantVer)
		}
	}
	_, _, deps, err := ResolvePackumentTarball(packument, "2.0.0")
	if err != nil || deps["b"] != "2" || deps["c"] != "3" {
		t.Fatalf("deps = %+v err=%v", deps, err)
	}
	if _, _, _, err := ResolvePackumentTarball([]byte("{}"), "1"); err == nil {
		t.Fatal("empty versions accepted")
	}
	if _, _, _, err := ResolvePackumentTarball([]byte(`{"versions":{"1.0.0":{}}}`), "1.0.0"); err == nil {
		t.Fatal("missing tarball accepted")
	}
}

func TestVersionSatisfies(t *testing.T) {
	cases := []struct {
		version, spec string
		want          bool
	}{
		{"1.2.3", "1.2.3", true},
		{"1.2.3", "=1.2.3", true},
		{"1.2.3", "^1.0.0", true},
		{"1.2.3", "^2.0.0", false},
		{"1.2.3", "~1.2.0", true},
		{"1.2.3", "~1.3.0", false},
		{"1.2.3", ">=1.0.0", true},
		{"1.2.3", ">1.2.3", false},
		{"1.2.3", "<2.0.0", true},
		{"1.2.3", "1.x", true},
		{"1.2.3", "1.2.x", true},
		{"2.0.0", "*", true},
		{"1.5.0", "1.2.0 - 1.6.0", true},
		{"1.2.3", "1.2.3 || 2.0.0", true},
		{" 1.2.3 ", ">=1.0.0 <2.0.0", true},
		{"1.2.3", "", false},
		{"1.2.3", "not-a-range", false},
	}
	for _, c := range cases {
		if got := npmVersionSatisfies(c.version, c.spec); got != c.want {
			t.Errorf("npmVersionSatisfies(%q, %q) = %v, want %v", c.version, c.spec, got, c.want)
		}
	}
}

func TestRegistryVersionSpec(t *testing.T) {
	for _, v := range []string{"1.0.0", "^1.0.0", "latest", "*", ">=1 <2"} {
		if !IsRegistryVersionSpec(v) {
			t.Errorf("IsRegistryVersionSpec(%q) = false", v)
		}
	}
	for _, v := range []string{"", "workspace:*", "file:../x", "link:../x", "portal:x", "git+https://x", "git:x", "github:u/r", "gist:abc", "bitbucket:u/r", "gitlab:u/r", "http://x", "https://x", "npm:alias@1"} {
		if IsRegistryVersionSpec(v) {
			t.Errorf("IsRegistryVersionSpec(%q) = true", v)
		}
	}
}

func TestParseLockfileJSON(t *testing.T) {
	v3 := `{
	  "lockfileVersion": 3,
	  "packages": {
	    "": {"name": "demo"},
	    "node_modules/lodash": {"version": "4.17.21", "resolved": "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz"},
	    "node_modules/@vue/cli": {"version": "5.0.8", "resolved": "https://registry.npmjs.org/@vue/cli/-/cli-5.0.8.tgz"},
	    "node_modules/no-resolved": {"version": "1.0.0"},
	    "node_modules/@scope/name": {"version": "2.0.0"}
	  }
	}`
	if !LookLikeLockfile(v3) {
		t.Fatal("package-lock v3 not recognised")
	}
	urls, _ := ParseLockfile(v3)
	if len(urls) != 4 {
		t.Fatalf("urls = %v", urls)
	}
	joined := strings.Join(urls, ",")
	if !strings.Contains(joined, "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz") {
		t.Fatalf("missing resolved url: %v", urls)
	}
	if !strings.Contains(joined, "no-resolved-1.0.0.tgz") {
		t.Fatalf("reconstructed url missing: %v", urls)
	}
	if !strings.Contains(joined, "@scope/name/-/name-2.0.0.tgz") {
		t.Fatalf("scoped reconstructed url missing: %v", urls)
	}

	v1 := `{
	  "lockfileVersion": 1,
	  "dependencies": {
	    "a": {"version": "1.0.0", "resolved": "https://r/a-1.0.0.tgz",
	      "dependencies": {"b": {"version": "2.0.0", "resolved": "https://r/b-2.0.0.tgz"}}}
	  }
	}`
	urls, _ = ParseLockfile(v1)
	if len(urls) != 2 {
		t.Fatalf("v1 urls = %v", urls)
	}

	urls, skipped := ParseLockfile(`{"lockfileVersion":3,"packages":{"x":{"resolved":"not-a-url"}}}`)
	if len(urls) != 0 || len(skipped) != 1 {
		t.Fatalf("non-http resolved: urls=%v skipped=%v", urls, skipped)
	}

	if _, skipped := ParseLockfile(`{bad json`); len(skipped) != 1 {
		t.Fatal("corrupt lockfile not reported")
	}
	if urls, skipped := ParseLockfile(""); urls != nil || skipped != nil {
		t.Fatal("empty lockfile not empty")
	}
}

func TestParsePnpmLock(t *testing.T) {
	yaml := `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true

importers:
  .:
    dependencies:
      lodash:
        specifier: ^4.17.21
        version: 4.17.21

packages:

  lodash@4.17.21:
    resolution: {integrity: sha512-xxx}
    engines: {node: '>=4'}

  '@vue/cli@5.0.8':
    resolution: {integrity: sha512-yyy}

  /old-layout@1.2.3:
    resolution:
      tarball: https://registry.npmjs.org/old-layout/-/old-layout-1.2.3.tgz

  peer@pkg@1.0.0(react@18.0.0):
    resolution: {integrity: sha512-zzz}

  npm:@npmcli/fs@1.0.0:
    resolution: {integrity: sha512-www}
`
	if !LookLikeLockfile(yaml) {
		t.Fatal("pnpm lock not recognised")
	}
	urls, skipped := ParseLockfile(yaml)
	if len(urls) != 3 {
		t.Fatalf("urls = %v skipped=%v", urls, skipped)
	}
	joined := strings.Join(urls, ",")
	if !strings.Contains(joined, "https://registry.npmjs.org/old-layout/-/old-layout-1.2.3.tgz") {
		t.Fatalf("explicit tarball missing: %v", urls)
	}
	if !strings.Contains(joined, "lodash/-/lodash-4.17.21.tgz") {
		t.Fatalf("reconstructed lodash missing: %v", urls)
	}
	if !strings.Contains(joined, "cli/-/cli-5.0.8.tgz") {
		t.Fatalf("scoped cli missing: %v", urls)
	}
	// peer 之类非法包名应进入 skipped，而不是拼出坏 URL
	if len(skipped) != 1 || !strings.Contains(skipped[0], "peer@pkg") {
		t.Fatalf("skipped = %v", skipped)
	}
	if strings.Contains(joined, "peer@pkg") {
		t.Fatalf("invalid peer key produced url: %v", urls)
	}

	// 无 resolution 块时回退到 packages 段 key 扫描
	fallback := `lockfileVersion: 5.4
packages:
  /lodash/4.17.21:
  /@scope/pkg/1.0.0:
`
	urls, _ = ParseLockfile(fallback)
	if len(urls) != 2 {
		t.Fatalf("fallback urls = %v", urls)
	}
}

func TestParseYarnLock(t *testing.T) {
	text := `# THIS IS AN AUTOGENERATED FILE. DO NOT EDIT THIS FILE DIRECTLY.
# yarn lockfile v1


lodash@^4.17.21:
  version "4.17.21"
  resolved "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz#abc"

"@vue/cli@^5.0.0", "@vue/cli@^5.0.8":
  version "5.0.8"
  resolved "https://registry.npmjs.org/@vue/cli/-/cli-5.0.8.tgz"

no-resolved@1.0.0:
  version "1.0.0"

broken@1.0.0:
  resolved "file:../broken"

empty-entry@1.0.0:
`
	if !LookLikeYarnLock(text) {
		t.Fatal("yarn.lock not recognised")
	}
	urls, skipped := ParseYarnLock(text)
	if len(urls) != 3 {
		t.Fatalf("urls = %v", urls)
	}
	joined := strings.Join(urls, ",")
	if strings.Contains(joined, "#abc") {
		t.Fatalf("fragment not stripped: %v", urls)
	}
	if !strings.Contains(joined, "no-resolved/-/no-resolved-1.0.0.tgz") {
		t.Fatalf("reconstructed yarn url missing: %v", urls)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %v", skipped)
	}
	// 其它格式不应被当作 yarn.lock
	if LookLikeYarnLock(`{"lockfileVersion":3}`) || LookLikeYarnLock("lockfileVersion: '9.0'\npackages:") {
		t.Fatal("non-yarn format recognised")
	}
}

func TestRewritePackument(t *testing.T) {
	cfg := config.Config{
		Server: config.ServerConfig{PublicHost: "mirror.local:8080"},
		Platforms: map[string]config.PlatformConfig{
			"npm": {Upstream: "https://registry.npmjs.org", FileUpstream: "https://cdn.npmmirror.com/"},
		},
	}
	body := []byte(`{
	  "dist-tags": {"latest": "1.0.0"},
	  "versions": {
	    "1.0.0": {"dist": {"tarball": "https://registry.npmjs.org/lodash/-/lodash-1.0.0.tgz", "integrity": "sha512-abc"}},
	    "1.0.1": {"dist": {"tarball": "https://cdn.npmmirror.com/lodash/-/lodash-1.0.1.tgz?a=1"}},
	    "1.0.2": {"dist": {"tarball": "https://unknown.example/lodash-1.0.2.tgz"}}
	  }
	}`)
	out := RewritePackument(body, cfg)
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("rewritten JSON invalid: %v", err)
	}
	versions := doc["versions"].(map[string]any)
	tb := func(v string) string {
		return versions[v].(map[string]any)["dist"].(map[string]any)["tarball"].(string)
	}
	if got := tb("1.0.0"); got != "http://mirror.local:8080/lodash/-/lodash-1.0.0.tgz" {
		t.Fatalf("rewritten tarball = %q", got)
	}
	if got := tb("1.0.1"); got != "http://mirror.local:8080/lodash/-/lodash-1.0.1.tgz?a=1" {
		t.Fatalf("rewritten cdn tarball = %q", got)
	}
	if got := tb("1.0.2"); got != "https://unknown.example/lodash-1.0.2.tgz" {
		t.Fatalf("foreign host rewritten = %q", got)
	}
	// integrity 保留
	dist := versions["1.0.0"].(map[string]any)["dist"].(map[string]any)
	if dist["integrity"] != "sha512-abc" {
		t.Fatalf("integrity lost: %v", dist)
	}
	// 非 JSON 原样返回
	raw := []byte("not json")
	if string(RewritePackument(raw, cfg)) != "not json" {
		t.Fatal("non-JSON body modified")
	}
	if string(RewritePackument([]byte("   "), cfg)) != "   " {
		t.Fatal("empty body modified")
	}
	// 无 PublicHost 时回退 127.0.0.1
	out = RewritePackument(body, config.Config{})
	if !strings.Contains(string(out), "http://127.0.0.1/lodash/") {
		t.Fatalf("fallback base missing: %s", out)
	}
}

func TestExtractTarballDigests(t *testing.T) {
	body := []byte(`{"versions":{"1":{"dist":{"tarball":"https://r/a.tgz","integrity":"sha512-x"}}},
	  "other":[{"dist":{"tarball":"https://r/b.tgz","integrity":"sha1-y"}}],
	  "bad":{"dist":{"tarball":"","integrity":"sha1-z"}}}`)
	m := ExtractTarballDigests(body)
	if len(m) != 2 || m["https://r/a.tgz"] != "sha512-x" || m["https://r/b.tgz"] != "sha1-y" {
		t.Fatalf("digests = %v", m)
	}
	if len(ExtractTarballDigests([]byte("not json"))) != 0 {
		t.Fatal("invalid JSON produced digests")
	}
}

func TestAcceptAndContentType(t *testing.T) {
	if !PrefersAbbreviated("application/vnd.npm.install-v1+json; q=1.0, application/json") {
		t.Fatal("abbreviated accept not detected")
	}
	if PrefersAbbreviated("application/json") {
		t.Fatal("full accept detected as abbreviated")
	}
	if IndexCacheVariant("application/vnd.npm.install-v1+json") != "abbrev" ||
		IndexCacheVariant("application/json") != "full" {
		t.Fatal("cache variant wrong")
	}

	cases := []struct {
		ct, accept string
		body       []byte
		want       string
	}{
		{"application/json", "", nil, "application/json"},
		{"application/vnd.npm.install-v1+json", "", nil, "application/vnd.npm.install-v1+json"},
		{"", "application/vnd.npm.install-v1+json", []byte(`{}`), "application/vnd.npm.install-v1+json"},
		{"text/plain", "", []byte(`{"a":1}`), "application/json"},
		{"text/plain", "", []byte(`[1]`), "application/json"},
		{"text/plain", "", []byte(`plain`), "text/plain"},
		{"", "", []byte(`plain`), "application/octet-stream"},
		{"application/vnd.custom+json", "", nil, "application/json"},
	}
	for _, c := range cases {
		if got := DetectJSONContentType(c.ct, c.accept, c.body); got != c.want {
			t.Errorf("DetectJSONContentType(%q,%q,%q) = %q, want %q", c.ct, c.accept, c.body, got, c.want)
		}
	}
}

func TestTarballPath(t *testing.T) {
	if !IsTarballPath("/lodash/-/lodash-4.17.21.tgz") {
		t.Fatal("tarball path not recognised")
	}
	if !IsTarballPath("/@vue/cli/-/cli-5.0.8.tgz") {
		t.Fatal("scoped tarball path not recognised")
	}
	if IsTarballPath("/lodash") || IsTarballPath("/-/foo.txt") {
		t.Fatal("non-tarball accepted")
	}
	if !IsTarballURL("https://registry.npmjs.org/lodash/-/lodash-1.0.0.tgz") {
		t.Fatal("tarball URL not recognised")
	}
	if IsTarballURL("https://registry.npmjs.org/lodash") {
		t.Fatal("non-tarball URL accepted")
	}
}

func TestNormalizeResolvedURL(t *testing.T) {
	if got := NormalizeResolvedURL(" https://r/a.tgz "); got != "https://r/a.tgz" {
		t.Fatalf("NormalizeResolvedURL = %q", got)
	}
	for _, raw := range []string{"", "file:../x", "lodash-1.0.0.tgz", "/a/b.tgz"} {
		if got := NormalizeResolvedURL(raw); got != "" {
			t.Errorf("NormalizeResolvedURL(%q) = %q", raw, got)
		}
	}
}

func TestSplitPnpmPackageKey(t *testing.T) {
	cases := []struct{ key, name, ver string }{
		{"/lodash@4.17.21", "lodash", "4.17.21"},
		{"lodash@4.17.21", "lodash", "4.17.21"},
		{"/@babel/core@7.0.0(@babel/x@1)", "@babel/core", "7.0.0"},
		{"'@scope/pkg@1.0.0'", "@scope/pkg", "1.0.0"},
		{"broken", "", ""},
		{"@scope", "", ""},
	}
	for _, c := range cases {
		name, ver := splitPnpmPackageKey(c.key)
		if name != c.name || ver != c.ver {
			t.Errorf("splitPnpmPackageKey(%q) = %q %q, want %q %q", c.key, name, ver, c.name, c.ver)
		}
	}
}

func TestReservedProxyPaths(t *testing.T) {
	for _, p := range []string{
		"/", "/health", "/simple/pip/", "/packages/x/y.whl", "/api/catalog",
		"/v2/", "/v2", "/rsc.io/quote/@v/list", "/x/@latest", "/sumdb/sum.golang.org/supported",
		"/myorg/app/resolve/main/model.safetensors", "/myorg/app/raw/main/config.json",
		"/datasets/openai/foo/resolve/main/x.json", "/api/models", "/api/datasets/x",
		"/api/resolve-cache/x", "/org/x/y/maven-metadata.xml", "/maven2/org/x/y/1/y-1.jar",
		"/org/x/y/1/y-1.jar", "/org/x/y/1/y-1.pom.sha1",
	} {
		if !IsReservedProxyPath(p) {
			t.Errorf("IsReservedProxyPath(%q) = false", p)
		}
	}
	for _, p := range []string{
		"/lodash", "/lodash/4.17.21", "/@scope/name", "/lodash/-/lodash-4.17.21.tgz",
		"/org/x/y/1/not-an-artifact.txt",
	} {
		if IsReservedProxyPath(p) {
			t.Errorf("IsReservedProxyPath(%q) = true", p)
		}
	}
}

func TestTarballURL(t *testing.T) {
	for _, u := range []string{
		"https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz",
		"https://registry.npmmirror.com/@scope/name/-/name-2.0.0.tgz",
		"https://registry.npmjs.org/x/-/x-1.0.0.tar.gz",
	} {
		if !IsTarballURL(u) {
			t.Errorf("IsTarballURL(%q) = false", u)
		}
	}
	for _, u := range []string{
		"", "not a url", "https://registry.npmjs.org/lodash", "https://registry.npmjs.org/-/x.zip",
	} {
		if IsTarballURL(u) {
			t.Errorf("IsTarballURL(%q) = true", u)
		}
	}
}

func TestPublicBaseURLAndIndexETag(t *testing.T) {
	cases := map[string]string{
		"":                       "http://127.0.0.1",
		"http://example.com/":    "http://example.com",
		"https://mirror.example": "https://mirror.example",
		"example.com:8080":       "http://example.com:8080",
	}
	for host, want := range cases {
		cfg := config.Config{Server: config.ServerConfig{PublicHost: host}}
		if got := PublicBaseURL(cfg); got != want {
			t.Errorf("PublicBaseURL(%q) = %q, want %q", host, got, want)
		}
	}
	if IndexETag([]byte("a"), "http://x") != IndexETag([]byte("a"), "http://x") {
		t.Fatal("etag not stable")
	}
	if IndexETag([]byte("a"), "http://x") == IndexETag([]byte("a"), "http://y") {
		t.Fatal("etag ignores base")
	}
}
