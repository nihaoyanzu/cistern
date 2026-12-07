package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/auth"
	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/store"
)

func testConfig(t *testing.T) *config.Manager {
	t.Helper()
	m, err := config.Open(config.Bootstrap{
		ProxyAddr: ":8081",
		AdminAddr: ":8082",
		DataDir:   t.TempDir(),
		LogLevel:  "info",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func testAuth(t *testing.T) *auth.Service {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open("", dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc, err := auth.New(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestBearerToken(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if got := bearerToken(r); got != "" {
		t.Fatalf("missing header = %q", got)
	}
	r.Header.Set("Authorization", "Basic abc")
	if got := bearerToken(r); got != "" {
		t.Fatalf("basic = %q", got)
	}
	r.Header.Set("Authorization", "Bearer tok123")
	if got := bearerToken(r); got != "tok123" {
		t.Fatalf("bearer = %q", got)
	}
	r.Header.Set("Authorization", "Bearer ")
	if got := bearerToken(r); got != "" {
		t.Fatalf("empty bearer = %q", got)
	}
}

func TestCORS(t *testing.T) {
	s := &Server{}
	called := false
	h := s.cors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusTeapot)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !called || rec.Code != http.StatusTeapot {
		t.Fatalf("get passthrough: called=%v code=%d", called, rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("allow origin = %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}

	called = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/", nil))
	if called {
		t.Fatal("OPTIONS reached next")
	}
	if rec.Code != http.StatusNoContent {
		t.Fatalf("options code = %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Methods") == "" {
		t.Fatal("allow methods missing")
	}
}

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, http.StatusCreated, map[string]string{"a": "b"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("code = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("ct = %q", got)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["a"] != "b" {
		t.Fatalf("body = %q err=%v", rec.Body.String(), err)
	}
}

func TestAuthHandlers(t *testing.T) {
	s := &Server{auth: testAuth(t), log: zap.NewNop()}

	// 错误 JSON
	rec := httptest.NewRecorder()
	s.login(rec, httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("{")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json code = %d", rec.Code)
	}

	// 错误密码
	rec = httptest.NewRecorder()
	s.login(rec, httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"admin","password":"wrong"}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password code = %d", rec.Code)
	}

	// 正确密码
	rec = httptest.NewRecorder()
	s.login(rec, httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"admin","password":"admin"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("login code = %d body=%s", rec.Code, rec.Body.String())
	}
	var loginBody map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &loginBody); err != nil {
		t.Fatal(err)
	}
	token, _ := loginBody["token"].(string)
	if token == "" || loginBody["username"] != "admin" {
		t.Fatalf("login body = %v", loginBody)
	}

	// me：无 token / 有 token
	rec = httptest.NewRecorder()
	s.me(rec, httptest.NewRequest(http.MethodGet, "/me", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("me no token = %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	s.me(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "admin") {
		t.Fatalf("me = %d %s", rec.Code, rec.Body.String())
	}

	// authRequired：放行合法 token
	req = httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	s.authRequired(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("authRequired valid = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.authRequired(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})).ServeHTTP(
		rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("authRequired invalid = %d", rec.Code)
	}

	// changePassword：旧密码错误 → 400
	req = httptest.NewRequest(http.MethodPost, "/password", strings.NewReader(`{"old_password":"nope","new_password":"newpass"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	s.changePassword(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong old password = %d", rec.Code)
	}
	// 错误 JSON → 400
	req = httptest.NewRequest(http.MethodPost, "/password", strings.NewReader("{"))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	s.changePassword(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad password json = %d", rec.Code)
	}
	// 正确修改
	req = httptest.NewRequest(http.MethodPost, "/password", strings.NewReader(`{"old_password":"admin","new_password":"newpass123"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	s.changePassword(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("change password = %d %s", rec.Code, rec.Body.String())
	}
	// 新密码可登录
	rec = httptest.NewRecorder()
	s.login(rec, httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"admin","password":"newpass123"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("login with new password = %d", rec.Code)
	}

	// logout 总是成功
	req = httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	s.logout(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout = %d", rec.Code)
	}
}

func TestNormalizeQueuePlatform(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"hf":      "huggingface",
		" HF ":    "huggingface",
		"go":      "goproxy",
		"GO":      "goproxy",
		"pypi":    "pypi",
		"docker":  "docker",
		"unknown": "unknown",
		"  nPm  ": "npm",
	}
	for in, want := range cases {
		if got := normalizeQueuePlatform(in); got != want {
			t.Errorf("normalizeQueuePlatform(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizePlatformQuery(t *testing.T) {
	cases := map[string]string{
		"":      "pypi",
		"pypi":  "pypi",
		"hf":    "huggingface",
		"go":    "goproxy",
		"NPM":   "npm",
		"weird": "weird",
	}
	for in, want := range cases {
		if got := normalizePlatformQuery(in); got != want {
			t.Errorf("normalizePlatformQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestListenPort(t *testing.T) {
	cases := map[string]string{
		"":            "8081",
		"  ":          "8081",
		":9000":       "9000",
		"127.0.0.1:1": "1",
		"[::1]:7000":  "7000",
		"bad":         "8081",
		":":           "8081",
	}
	for in, want := range cases {
		if got := listenPort(in); got != want {
			t.Errorf("listenPort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePositiveInt(t *testing.T) {
	cases := []struct {
		raw      string
		fallback int
		want     int
	}{
		{"", 10, 10},
		{"  ", 10, 10},
		{"5", 10, 5},
		{" 7 ", 10, 7},
		{"0", 10, 10},
		{"-3", 10, 10},
		{"abc", 10, 10},
	}
	for _, c := range cases {
		if got := parsePositiveInt(c.raw, c.fallback); got != c.want {
			t.Errorf("parsePositiveInt(%q,%d) = %d, want %d", c.raw, c.fallback, got, c.want)
		}
	}
}

func TestVersionGreater(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"", "", false},
		{"1.0.0", "", true},
		{"", "1.0.0", false},
		{"2.0.0", "1.0.0", true},
		{"1.0.0", "2.0.0", false},
		{"1.0.0", "1.0.0", false},
		{"1.0.0rc1", "1.0.0", false},
		{"v2", "v1", true},
		{"zzz", "aaa", true},
	}
	for _, c := range cases {
		if got := versionGreater(c.a, c.b); got != c.want {
			t.Errorf("versionGreater(%q,%q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestNpmHelpers(t *testing.T) {
	cases := map[string]string{
		"/lodash/-/lodash-1.2.3.tgz":  "lodash",
		"/@scope/pkg/-/pkg-1.2.3.tgz": "@scope/pkg",
		"lodash/-/lodash-1.2.3.tgz":   "lodash",
		"/no-separator.tgz":           "",
		"":                            "",
	}
	for in, want := range cases {
		if got := npmNameFromTarballPath(in); got != want {
			t.Errorf("npmNameFromTarballPath(%q) = %q, want %q", in, got, want)
		}
	}
	if !looksLikeSemver("1.0.0") || !looksLikeSemver("1.0.0-beta.1+build") {
		t.Fatal("valid semver rejected")
	}
	for _, v := range []string{"", "v1.0.0", "-1.0.0", "1_0_0", "latest"} {
		if looksLikeSemver(v) {
			t.Errorf("looksLikeSemver(%q) = true", v)
		}
	}
}

func TestLocalNameEqual(t *testing.T) {
	if !localNameEqual("pypi", "Foo_Bar", "foo-bar") {
		t.Fatal("pypi normalized equality failed")
	}
	if localNameEqual("pypi", "a", "b") {
		t.Fatal("pypi different names equal")
	}
	if !localNameEqual("npm", " React ", "react") {
		t.Fatal("case-insensitive equality failed")
	}
	if localNameEqual("npm", "react", "vue") {
		t.Fatal("different npm names equal")
	}
}

func TestPyPISimpleRootVariants(t *testing.T) {
	cases := map[string]string{
		"":                             "",
		"https://pypi.org":             "https://pypi.org/simple/",
		"https://pypi.org/":            "https://pypi.org/simple/",
		"https://pypi.org/simple":      "https://pypi.org/simple/",
		"https://pypi.org/simple/":     "https://pypi.org/simple/",
		"https://mirror.example/pypi/": "https://mirror.example/pypi/simple/",
	}
	for in, want := range cases {
		if got := pypiSimpleRoot(in); got != want {
			t.Errorf("pypiSimpleRoot(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDownloadSignature(t *testing.T) {
	s := &Server{downloadSecret: []byte("secret")}
	a := s.downloadSignature("key", 123)
	b := s.downloadSignature("key", 123)
	if base64.RawURLEncoding.EncodeToString(a) != base64.RawURLEncoding.EncodeToString(b) {
		t.Fatal("signature not deterministic")
	}
	if base64.RawURLEncoding.EncodeToString(a) == base64.RawURLEncoding.EncodeToString(s.downloadSignature("key", 124)) {
		t.Fatal("signature ignores expiry")
	}
	if base64.RawURLEncoding.EncodeToString(a) == base64.RawURLEncoding.EncodeToString(s.downloadSignature("other", 123)) {
		t.Fatal("signature ignores key")
	}
	other := &Server{downloadSecret: []byte("different")}
	if base64.RawURLEncoding.EncodeToString(a) == base64.RawURLEncoding.EncodeToString(other.downloadSignature("key", 123)) {
		t.Fatal("signature ignores secret")
	}
}

func TestLocalIdentity(t *testing.T) {
	cases := []struct {
		platform string
		entry    cache.Entry
		name     string
		version  string
		typ      string
		ok       bool
	}{
		{
			"huggingface",
			cache.Entry{SourceURL: "https://huggingface.co/owner/repo/resolve/main/model.bin", Kind: "package"},
			"owner/repo", "main", "package", true,
		},
		{
			"huggingface",
			cache.Entry{SourceURL: "https://huggingface.co/datasets/owner/data/resolve/dev/x.csv", Kind: "package"},
			// resolve 路径里的 revision 不解析为版本（与持久化行为一致）
			"datasets/owner/data", "", "package", true,
		},
		{
			"goproxy",
			cache.Entry{SourceURL: "https://proxy.golang.org/github.com/a/b/@v/v1.2.3.zip"},
			"github.com/a/b", "v1.2.3", "other", true,
		},
		{
			"docker",
			cache.Entry{SourceURL: "https://registry-1.docker.io/v2/library/nginx/manifests/latest"},
			"library/nginx", "latest", "other", true,
		},
		{
			"docker",
			cache.Entry{Key: "docker:blob:sha256:abc"},
			"blob", "sha256:abc", "other", true,
		},
		{
			"maven",
			cache.Entry{SourceURL: "https://repo1.maven.org/maven2/org/x/y/1/y-1.jar"},
			"org.x:y", "1", "other", true,
		},
		{
			"maven",
			cache.Entry{SourceURL: "https://repo1.maven.org/maven2/org/x/y/maven-metadata.xml"},
			"org.x:y", "", "index", true,
		},
		{
			"npm",
			cache.Entry{SourceURL: "https://registry.npmjs.org/@scope/pkg/-/pkg-1.2.3.tgz"},
			"@scope/pkg", "1.2.3", "other", true,
		},
	}
	for _, c := range cases {
		name, version, _, typ, ok := localIdentity(c.platform, c.entry)
		if ok != c.ok || name != c.name || version != c.version || (c.typ != "" && typ != c.typ) {
			t.Errorf("localIdentity(%s, %s) = %q %q %q %v, want %q %q %q %v",
				c.platform, c.entry.SourceURL, name, version, typ, ok, c.name, c.version, c.typ, c.ok)
		}
	}
}

func TestPlatformOfEntry(t *testing.T) {
	if got := platformOfEntry(cache.Entry{Key: "pypi:pkg:x", Kind: "package"}); got != "pypi" {
		t.Fatalf("platform = %q", got)
	}
	e := cache.Entry{Key: "docker:blob:sha256:abc", Kind: "package"}
	if !entryBelongsToPlatform(e, "docker") {
		t.Fatal("entry does not belong to docker")
	}
	if entryBelongsToPlatform(e, "pypi") {
		t.Fatal("docker entry belongs to pypi")
	}
}

func TestGetPublicGuide(t *testing.T) {
	s := &Server{cfg: testConfig(t), log: zap.NewNop()}
	rec := httptest.NewRecorder()
	s.getPublicGuide(rec, httptest.NewRequest(http.MethodGet, "/guide", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["proxy_port"] != "8081" {
		t.Fatalf("proxy_port = %v", body["proxy_port"])
	}
	mods, _ := body["modules"].([]any)
	if len(mods) == 0 {
		t.Fatal("no modules listed")
	}
	for _, m := range mods {
		mod := m.(map[string]any)
		if mod["id"] == "" || mod["enabled"] == nil {
			t.Fatalf("module = %v", mod)
		}
	}
}

func TestGetConfigDefaultsOK(t *testing.T) {
	s := &Server{cfg: testConfig(t), log: zap.NewNop()}
	rec := httptest.NewRecorder()
	s.getConfig(rec, httptest.NewRequest(http.MethodGet, "/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	var cfg config.Config
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.ProxyAddr == "" {
		t.Fatal("proxy addr empty")
	}
}

func TestQueueValidation(t *testing.T) {
	// clearQueue 的参数校验不依赖其它组件
	s := &Server{log: zap.NewNop()}
	req := httptest.NewRequest(http.MethodDelete, "/queue?mode=bogus", nil)
	rec := httptest.NewRecorder()
	s.clearQueue(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad mode code = %d", rec.Code)
	}
}
