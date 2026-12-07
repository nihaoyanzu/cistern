package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

func TestCacheLabelForErr(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, "miss"},
		{context.Canceled, "cancelled"},
		{context.DeadlineExceeded, "timeout"},
		{errors.New("http: context canceled"), "cancelled"},
		{errors.New("context cancelled by peer"), "cancelled"},
		{errors.New("read tcp: i/o timeout"), "timeout"},
		{errors.New("deadline exceeded while reading"), "timeout"},
		{errors.New("connection refused"), "miss"},
	}
	for _, c := range cases {
		if got := cacheLabelForErr(c.err); got != c.want {
			t.Errorf("cacheLabelForErr(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestMatchETag(t *testing.T) {
	cases := []struct {
		inm, etag string
		want      bool
	}{
		{"", `"a"`, false},
		{`"a"`, "", false},
		{"*", `"a"`, true},
		{"*", "", false},
		{`"a"`, `"a"`, true},
		{`W/"a"`, `"a"`, false},
		{`"x", "a" , "b"`, `"a"`, true},
		{` "b" `, `"b"`, true},
		{`"c"`, `"a"`, false},
	}
	for _, c := range cases {
		if got := matchETag(c.inm, c.etag); got != c.want {
			t.Errorf("matchETag(%q,%q) = %v, want %v", c.inm, c.etag, got, c.want)
		}
	}
}

func TestWriteProxyHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	h := http.Header{}
	h.Set("Content-Type", "text/plain")
	h.Set("ETag", `"abc"`)
	h.Set("X-Custom", "v")
	writeProxyHeaders(rec, h, "application/json", http.StatusAccepted, "MISS", "proxy", true)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("content type = %q", got)
	}
	// ETag 由代理按改写后内容重算，上游值必须被剥离
	if got := rec.Header().Get("ETag"); got != "" {
		t.Fatalf("upstream etag kept: %q", got)
	}
	if got := rec.Header().Get("X-Custom"); got != "v" {
		t.Fatalf("custom = %q", got)
	}
	if got := rec.Header().Get("X-Cache"); got != "MISS" {
		t.Fatalf("x-cache = %q", got)
	}
	if got := rec.Header().Get("X-Cistern-Strategy"); got != "proxy" {
		t.Fatalf("strategy = %q", got)
	}
	if got := rec.Header().Get("X-Cistern-Boost"); got != "1" {
		t.Fatalf("boost = %q", got)
	}

	// ct 由调用方负责（上游缺省时可能为空）；不 boost 时不带 boost 头
	rec = httptest.NewRecorder()
	h = http.Header{"Content-Type": {"text/html"}}
	writeProxyHeaders(rec, h, "", http.StatusOK, "HIT", "cache", false)
	if got := rec.Header().Get("Content-Type"); got != "" {
		t.Fatalf("implicit upstream ct = %q", got)
	}
	if got := rec.Header().Get("X-Cistern-Boost"); got != "" {
		t.Fatalf("unexpected boost = %q", got)
	}
}

func TestApplyRequestPublicHost(t *testing.T) {
	cfg := config.Config{}
	r := httptest.NewRequest(http.MethodGet, "http://mirror.local/x", nil)
	cfg = applyRequestPublicHost(cfg, r)
	if cfg.Server.PublicHost != "http://mirror.local" {
		t.Fatalf("public host = %q", cfg.Server.PublicHost)
	}

	// TLS → https
	r2 := httptest.NewRequest(http.MethodGet, "https://mirror.local/x", nil)
	if got := applyRequestPublicHost(config.Config{}, r2); got.Server.PublicHost != "https://mirror.local" {
		t.Fatalf("tls public host = %q", got.Server.PublicHost)
	}

	// X-Forwarded-Proto 优先，多值取第一个
	r3 := httptest.NewRequest(http.MethodGet, "http://mirror.local/x", nil)
	r3.Header.Set("X-Forwarded-Proto", "https, http")
	if got := applyRequestPublicHost(config.Config{}, r3); got.Server.PublicHost != "https://mirror.local" {
		t.Fatalf("forwarded public host = %q", got.Server.PublicHost)
	}
	// 非法 proto 回退 http
	r4 := httptest.NewRequest(http.MethodGet, "http://mirror.local/x", nil)
	r4.Header.Set("X-Forwarded-Proto", "gopher")
	if got := applyRequestPublicHost(config.Config{}, r4); got.Server.PublicHost != "http://mirror.local" {
		t.Fatalf("invalid forwarded = %q", got.Server.PublicHost)
	}
	// 空 Host 不改写
	r5 := httptest.NewRequest(http.MethodGet, "http://mirror.local/x", nil)
	r5.Host = ""
	if got := applyRequestPublicHost(config.Config{}, r5); got.Server.PublicHost != "" {
		t.Fatalf("empty host = %q", got.Server.PublicHost)
	}
}

func TestStatusSuggestsAuth(t *testing.T) {
	for _, msg := range []string{"HTTP 401", "Unauthorized", "status 403", "Forbidden by policy"} {
		if !statusSuggestsAuth(errors.New(msg)) {
			t.Errorf("statusSuggestsAuth(%q) = false", msg)
		}
	}
	for _, msg := range []string{"500", "timeout", "not found"} {
		if statusSuggestsAuth(errors.New(msg)) {
			t.Errorf("statusSuggestsAuth(%q) = true", msg)
		}
	}
	if statusSuggestsAuth(nil) {
		t.Fatal("nil error")
	}
}

func TestLooksLikeNonArtifactBlobType(t *testing.T) {
	for _, ct := range []string{
		"text/html; charset=utf-8",
		"application/vnd.docker.distribution.manifest.v2+json",
		"application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json",
	} {
		if !looksLikeNonArtifactBlobType(ct) {
			t.Errorf("looksLikeNonArtifactBlobType(%q) = false", ct)
		}
	}
	for _, ct := range []string{
		"",
		"application/octet-stream",
		"application/zip",
		"application/vnd.oci.image.layer.v1.tar+gzip",
	} {
		if looksLikeNonArtifactBlobType(ct) {
			t.Errorf("looksLikeNonArtifactBlobType(%q) = true", ct)
		}
	}
}

func TestStripXetFromHeader(t *testing.T) {
	h := http.Header{"X-Xet-Info": {"a"}, "Link": {`<a>; rel="xet-auth"`}}
	stripXetFromHeader(h)
	if _, ok := h["X-Xet-Info"]; ok {
		t.Fatal("xet header kept")
	}
	if _, ok := h["Link"]; ok {
		t.Fatal("xet link kept")
	}
	stripXetFromHeader(nil) // 不应 panic
}

func TestIndexContentTypeDelegation(t *testing.T) {
	npmPlat := platform.ByName("npm")
	if npmPlat == nil {
		t.Skip("npm platform not registered")
	}
	if got := indexContentType(npmPlat, "", "application/vnd.npm.install-v1+json", []byte(`{}`)); got != "application/vnd.npm.install-v1+json" {
		t.Fatalf("npm index ct = %q", got)
	}
	pypiPlat := platform.ByName("pypi")
	if pypiPlat != nil {
		got := indexContentType(pypiPlat, "text/html", "", []byte(`{}`))
		if got == "" {
			t.Fatal("pypi index ct empty")
		}
	}
	// 不实现 detector 的平台回退到通用检测
	// 不实现 detector 的平台回退到通用检测（历史 PyPI 默认 JSON 类型）
	if got := indexContentType(nil, "application/json", "", nil); got != "application/vnd.pypi.simple.v1+json" {
		t.Fatalf("fallback ct = %q", got)
	}
}

func TestDecorateIndexHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	// 非 decorator 平台：不应 panic，也不写头
	decorateIndexHeaders(rec, nil, []byte(`{}`))
	if len(rec.Header()) != 0 {
		t.Fatalf("headers = %v", rec.Header())
	}
	dockerPlat := platform.ByName("docker")
	if dockerPlat == nil {
		return
	}
	rec = httptest.NewRecorder()
	decorateIndexHeaders(rec, dockerPlat, []byte(`{}`))
	_ = rec.Result().Header // 允许实现按需写头，这里只验证不 panic
}

func newTestCache(t *testing.T) *cache.Manager {
	t.Helper()
	m, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func TestServeDownloadResultFull(t *testing.T) {
	m := newTestCache(t)
	body := []byte("cached-body")
	ent, err := m.PutBytes("pkg:test", body, "application/octet-stream", 3600, cache.Meta{
		SourceURL:  "https://up.example/a.bin",
		Kind:       "package",
		RepoCommit: "deadbeef",
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cache: m, log: zap.NewNop()}

	// HIT
	rec := httptest.NewRecorder()
	res := &downloader.Result{Entry: ent, ContentType: "application/octet-stream", Size: int64(len(body)), FromCache: true}
	label, streaming, err := s.serveDownloadResultFull(rec, res, true)
	if err != nil || streaming {
		t.Fatalf("serve = %v streaming=%v", err, streaming)
	}
	if label != "hit" {
		t.Fatalf("label = %q", label)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != string(body) {
		t.Fatalf("body = %q code=%d", rec.Body.String(), rec.Code)
	}
	if got := rec.Header().Get("Content-Length"); got != "11" {
		t.Fatalf("content-length = %q", got)
	}
	if got := rec.Header().Get("X-Cache"); got != "HIT" {
		t.Fatalf("x-cache = %q", got)
	}
	if got := rec.Header().Get("X-Cistern-Strategy"); got != "cache" {
		t.Fatalf("strategy = %q", got)
	}
	if got := rec.Header().Get("X-Cistern-Boost"); got != "1" {
		t.Fatalf("boost = %q", got)
	}
	if got := rec.Header().Get("X-Repo-Commit"); got != "deadbeef" {
		t.Fatalf("repo commit = %q", got)
	}

	// MISS + 自定义策略；Size 缺省回退 entry 大小
	rec = httptest.NewRecorder()
	res = &downloader.Result{Entry: ent, Strategy: "serial"}
	label, _, err = s.serveDownloadResultFull(rec, res, false)
	if err != nil || label != "miss" {
		t.Fatalf("miss = %q %v", label, err)
	}
	if got := rec.Header().Get("X-Cache"); got != "MISS" {
		t.Fatalf("x-cache = %q", got)
	}
	if got := rec.Header().Get("X-Cistern-Strategy"); got != "serial" {
		t.Fatalf("strategy = %q", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "11" {
		t.Fatalf("fallback content-length = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("fallback content type = %q", got)
	}

	// 空结果 / 缓存键缺失 → 500
	for _, bad := range []*downloader.Result{nil, {}, {Entry: &cache.Entry{}}} {
		rec = httptest.NewRecorder()
		if _, _, err := s.serveDownloadResultFull(rec, bad, false); err == nil {
			t.Fatal("invalid result accepted")
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("invalid result code = %d", rec.Code)
		}
	}

	// 缓存里不存在该键 → 500
	rec = httptest.NewRecorder()
	if _, _, err := s.serveDownloadResultFull(rec, &downloader.Result{Entry: &cache.Entry{Key: "missing"}}, false); err == nil {
		t.Fatal("missing cache entry served")
	}
}
