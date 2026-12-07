package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestLookLikeCompose(t *testing.T) {
	text := "services:\n  web:\n    image: nginx:1.27\n  db:\n    image: library/redis:7\n"
	if !LookLikeCompose(text) {
		t.Fatal("compose not recognised")
	}
	for _, s := range []string{
		"",
		`{"lockfileVersion": 3, "packages": {}}`,
		"services:\n  web:\n    build: .",
		"image: nginx:1.27",
	} {
		if LookLikeCompose(s) {
			t.Errorf("LookLikeCompose(%q) = true", s)
		}
	}
}

func TestParseComposeImages(t *testing.T) {
	text := strings.Join([]string{
		"services:",
		"  web:",
		"    image: nginx:1.27",
		"  alt:",
		"    image: 'library/redis:7'",
		`  env:`,
		`    image: "${DB_IMAGE}"`,
		"  bad:",
		"    image: django",
		"  dup:",
		"    image: nginx:1.27",
	}, "\n")
	refs, skipped := ParseComposeImages(text)
	if len(refs) != 2 {
		t.Fatalf("refs = %+v", refs)
	}
	if refs[0].Repo != "library/nginx" || refs[0].Tag != "1.27" {
		t.Fatalf("refs[0] = %+v", refs[0])
	}
	if refs[1].Repo != "library/redis" || refs[1].Tag != "7" {
		t.Fatalf("refs[1] = %+v", refs[1])
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %v", skipped)
	}
}

func TestManifestHelpers(t *testing.T) {
	if IndexETag([]byte("a")) != IndexETag([]byte("a")) {
		t.Fatal("etag not stable")
	}
	if IndexETag([]byte("a")) == IndexETag([]byte("b")) {
		t.Fatal("etag collision")
	}

	cases := []struct {
		ct   string
		body []byte
		want string
	}{
		{"application/vnd.oci.image.index.v1+json; charset=utf-8", nil, "application/vnd.oci.image.index.v1+json"},
		{"", []byte(`{"mediaType":"application/vnd.docker.distribution.manifest.v2+json"}`), "application/vnd.docker.distribution.manifest.v2+json"},
		{"", []byte(`{"schemaVersion":2}`), "application/vnd.docker.distribution.manifest.v2+json"},
		{"text/plain", []byte("not json"), "text/plain"},
		{"", []byte("not json"), "application/octet-stream"},
	}
	for _, c := range cases {
		if got := DetectManifestContentType(c.ct, c.body); got != c.want {
			t.Errorf("DetectManifestContentType(%q, %q) = %q, want %q", c.ct, c.body, got, c.want)
		}
	}

	baseCases := []struct {
		host, want string
	}{
		{"", "http://127.0.0.1"},
		{"http://example.com/", "http://example.com"},
		{"https://mirror.example.com", "https://mirror.example.com"},
		{"example.com:5000", "http://example.com:5000"},
	}
	for _, c := range baseCases {
		cfg := config.Config{Server: config.ServerConfig{PublicHost: c.host}}
		if got := PublicBaseURL(cfg); got != c.want {
			t.Errorf("PublicBaseURL(%q) = %q, want %q", c.host, got, c.want)
		}
	}

	svcCases := []struct {
		in, want string
	}{
		{"https://registry-1.docker.io", "registry.docker.io"},
		{"docker.io", "registry.docker.io"},
		{"https://ghcr.io/", "ghcr.io"},
		{"myreg.example.com", "myreg.example.com"},
		{"myreg.example.com:5000", "myreg.example.com"},
	}
	for _, c := range svcCases {
		if got := AuthServiceFromRegistry(c.in); got != c.want {
			t.Errorf("AuthServiceFromRegistry(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRegistryURLs(t *testing.T) {
	if got := RegistryBlobURL("https://reg/", "/myorg/app/", "SHA256:ABC"); got != "https://reg/v2/myorg/app/blobs/sha256:abc" {
		t.Fatalf("RegistryBlobURL = %q", got)
	}
	if got := RegistryManifestURL("https://reg/", "myorg/app", "sha256:abc"); got != "https://reg/v2/myorg/app/manifests/sha256:abc" {
		t.Fatalf("digest manifest URL = %q", got)
	}
	if got := RegistryManifestURL("https://reg", "/myorg/app/", "v1.0.0"); got != "https://reg/v2/myorg/app/manifests/v1.0.0" {
		t.Fatalf("tag manifest URL = %q", got)
	}
	if !IsManifestPath("/v2/myorg/app/manifests/latest") {
		t.Fatal("manifest path not recognised")
	}
	if IsManifestPath("/v2/") || IsManifestPath("/not/v2") {
		t.Fatal("non-manifest path accepted")
	}
}

func TestTokenSourceRequiresChallenge(t *testing.T) {
	ts := NewTokenSource("svc", nil)
	if ts.HasRealm() {
		t.Fatal("new token source has realm")
	}
	if _, err := ts.Bearer(context.Background(), "library/nginx"); err == nil {
		t.Fatal("Bearer without realm succeeded")
	}
	ts.ApplyChallenge(BearerChallenge{})
	if ts.HasRealm() {
		t.Fatal("empty challenge applied")
	}
	var nilTS *TokenSource
	nilTS.ApplyChallenge(BearerChallenge{Realm: "https://x"})
	if nilTS.HasRealm() {
		t.Fatal("nil token source reports realm")
	}
}

func TestTokenSourceFetchAndCache(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.URL.Path != "/token" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("service"); got != "registry.example.com" {
			t.Errorf("service = %q", got)
		}
		if got := r.URL.Query().Get("scope"); got != "repository:library/nginx:pull" {
			t.Errorf("scope = %q", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok", "expires_in": 300})
	}))
	defer srv.Close()

	ts := NewTokenSource("initial", srv.Client())
	ts.ApplyChallenge(BearerChallenge{Realm: srv.URL + "/token", Service: "registry.example.com"})
	if !ts.HasRealm() {
		t.Fatal("realm not learned")
	}
	tok, err := ts.Bearer(context.Background(), "nginx")
	if err != nil || tok != "tok" {
		t.Fatalf("Bearer = %q %v", tok, err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("hits = %d", hits)
	}
	// 缓存命中不再请求
	if tok, err := ts.Bearer(context.Background(), "library/nginx"); err != nil || tok != "tok" {
		t.Fatalf("cached Bearer = %q %v", tok, err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("cached hits = %d", hits)
	}
	// Invalidate 后重新换票
	ts.Invalidate("nginx")
	if _, err := ts.Bearer(context.Background(), "nginx"); err != nil {
		t.Fatalf("Bearer after invalidate: %v", err)
	}
	if atomic.LoadInt32(&hits) != 2 {
		t.Fatalf("hits after invalidate = %d", hits)
	}
	// 新 challenge 清空旧票
	ts.ApplyChallenge(BearerChallenge{Realm: srv.URL + "/token", Service: "registry.example.com"})
	if _, err := ts.Bearer(context.Background(), "nginx"); err != nil {
		t.Fatalf("Bearer after challenge: %v", err)
	}
	if atomic.LoadInt32(&hits) != 3 {
		t.Fatalf("hits after challenge = %d", hits)
	}
}

func TestTokenSourceTokenVariants(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/access":
			_, _ = w.Write([]byte(`{"access_token":"at"}`))
		case "/empty":
			_, _ = w.Write([]byte(`{}`))
		case "/bad":
			_, _ = w.Write([]byte(`not-json`))
		case "/fail":
			http.Error(w, "nope", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cases := []struct {
		path    string
		wantTok string
		wantErr bool
	}{
		{"/access", "at", false},
		{"/empty", "", true},
		{"/bad", "", true},
		{"/fail", "", true},
	}
	for _, c := range cases {
		ts := NewTokenSource("svc", srv.Client())
		ts.ApplyChallenge(BearerChallenge{Realm: srv.URL + c.path})
		tok, err := ts.Bearer(context.Background(), "nginx")
		if (err != nil) != c.wantErr || tok != c.wantTok {
			t.Errorf("%s: Bearer = %q %v, want %q err=%v", c.path, tok, err, c.wantTok, c.wantErr)
		}
	}

	if truncate("abc", 10) != "abc" || truncate("abcdef", 3) != "abc" {
		t.Fatal("truncate")
	}
}

func TestDefaultTargetArchs(t *testing.T) {
	archs := DefaultTargetArchs([]string{"linux", "linux-arm", "win32", "win-arm", "darwin", "darwin-arm", "weird", "linux"})
	want := map[string]bool{
		"linux/amd64/":   true,
		"linux/arm64/":   true,
		"windows/amd64/": true,
		"windows/arm64/": true,
	}
	if len(archs) != len(want) {
		t.Fatalf("archs = %+v", archs)
	}
	for _, a := range archs {
		key := a.OS + "/" + a.Architecture + "/" + a.Variant
		if !want[key] {
			t.Errorf("unexpected arch %q", key)
		}
	}
	empty := DefaultTargetArchs(nil)
	if len(empty) != 1 || empty[0].OS != "linux" || empty[0].Architecture != "amd64" {
		t.Fatalf("default archs = %+v", empty)
	}
}

func TestResolveBlobURLsSingleManifest(t *testing.T) {
	manifest := `{"mediaType":"application/vnd.docker.distribution.manifest.v2+json","config":{"digest":"sha256:cfg"},"layers":[{"digest":"sha256:lay"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/myorg/app/manifests/latest" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
		_, _ = w.Write([]byte(manifest))
	}))
	defer srv.Close()

	tokens := NewTokenSource("svc", srv.Client())
	urls, manifests, err := ResolveBlobURLs(context.Background(), srv.Client(), tokens, srv.URL, ImageRef{Repo: "myorg/app", Tag: "latest"}, DefaultTargetArchs(nil))
	if err != nil {
		t.Fatalf("ResolveBlobURLs: %v", err)
	}
	if len(manifests) != 1 || manifests[0].ContentType == "" {
		t.Fatalf("manifests = %+v", manifests)
	}
	got := strings.Join(urls, ",")
	if !strings.Contains(got, "/blobs/sha256:cfg") || !strings.Contains(got, "/blobs/sha256:lay") || len(urls) != 2 {
		t.Fatalf("urls = %v", urls)
	}
}

func TestResolveBlobURLsManifestList(t *testing.T) {
	list := `{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[
	  {"digest":"sha256:amd","mediaType":"application/vnd.oci.image.manifest.v1+json","platform":{"os":"linux","architecture":"amd64"}},
	  {"digest":"sha256:arm","mediaType":"application/vnd.oci.image.manifest.v1+json","platform":{"os":"linux","architecture":"arm64"}},
	  {"digest":"sha256:win","mediaType":"application/vnd.oci.image.manifest.v1+json","platform":{"os":"windows","architecture":"amd64"}}
	]}`
	child := func(name string) string {
		return `{"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":"sha256:cfg-` + name + `"},"layers":[{"digest":"sha256:lay-` + name + `"}]}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
		switch r.URL.Path {
		case "/v2/myorg/app/manifests/latest":
			_, _ = w.Write([]byte(list))
		case "/v2/myorg/app/manifests/sha256:amd":
			_, _ = w.Write([]byte(child("amd")))
		case "/v2/myorg/app/manifests/sha256:arm":
			_, _ = w.Write([]byte(child("arm")))
		case "/v2/myorg/app/manifests/sha256:win":
			_, _ = w.Write([]byte(child("win")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tokens := NewTokenSource("svc", srv.Client())
	urls, manifests, err := ResolveBlobURLs(context.Background(), srv.Client(), tokens, srv.URL, ImageRef{Repo: "myorg/app", Tag: "latest"}, []TargetArch{{OS: "linux", Architecture: "amd64"}})
	if err != nil {
		t.Fatalf("ResolveBlobURLs: %v", err)
	}
	if len(manifests) != 2 {
		t.Fatalf("manifests = %d", len(manifests))
	}
	got := strings.Join(urls, ",")
	if !strings.Contains(got, "cfg-amd") || !strings.Contains(got, "lay-amd") {
		t.Fatalf("urls = %v", urls)
	}
	if strings.Contains(got, "arm") || strings.Contains(got, "win") {
		t.Fatalf("unexpected arch urls = %v", urls)
	}

	// 无匹配架构
	if _, _, err := ResolveBlobURLs(context.Background(), srv.Client(), tokens, srv.URL, ImageRef{Repo: "myorg/app", Tag: "latest"}, []TargetArch{{OS: "plan9", Architecture: "mips"}}); err == nil {
		t.Fatal("no matching arch succeeded")
	}
}

func TestResolveBlobURLErrors(t *testing.T) {
	if _, _, err := ResolveBlobURLs(context.Background(), nil, nil, "https://reg", ImageRef{Repo: "x/y", Tag: "1"}, nil); err == nil {
		t.Fatal("nil token source accepted")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/x/y/manifests/badjson":
			_, _ = w.Write([]byte("not json"))
		case "/v2/x/y/manifests/noauth":
			w.WriteHeader(http.StatusUnauthorized)
		case "/v2/x/y/manifests/500":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tokens := NewTokenSource("svc", srv.Client())
	for _, tag := range []string{"badjson", "noauth", "500"} {
		if _, _, err := ResolveBlobURLs(context.Background(), srv.Client(), tokens, srv.URL, ImageRef{Repo: "x/y", Tag: tag}, nil); err == nil {
			t.Errorf("tag %s succeeded", tag)
		}
	}
}

func TestResolveBlobURLsAuthChallenge(t *testing.T) {
	var tokenRealm string
	var authed int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"token":"tok"}`))
			return
		case "/v2/x/y/manifests/latest":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+tokenRealm+`",service="registry"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			atomic.AddInt32(&authed, 1)
			_, _ = w.Write([]byte(`{"mediaType":"application/vnd.docker.distribution.manifest.v2+json","config":{"digest":"sha256:cfg"},"layers":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tokenRealm = srv.URL + "/token"

	tokens := NewTokenSource("initial", srv.Client())
	urls, manifests, err := ResolveBlobURLs(context.Background(), srv.Client(), tokens, srv.URL, ImageRef{Repo: "x/y", Tag: "latest"}, nil)
	if err != nil {
		t.Fatalf("ResolveBlobURLs: %v", err)
	}
	if !tokens.HasRealm() || atomic.LoadInt32(&authed) != 1 {
		t.Fatalf("realm=%v authed=%d", tokens.HasRealm(), authed)
	}
	if len(manifests) != 1 || len(urls) != 1 || !strings.Contains(urls[0], "sha256:cfg") {
		t.Fatalf("urls=%v manifests=%d", urls, len(manifests))
	}
}
