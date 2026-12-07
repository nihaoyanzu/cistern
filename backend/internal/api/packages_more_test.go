package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
)

func newPackageServer(t *testing.T) *Server {
	t.Helper()
	cfg, err := config.Open(config.Bootstrap{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfg.Close() })
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return &Server{
		cfg:         cfg,
		cache:       manager,
		searchCache: map[string]searchCacheEntry{},
	}
}

func putArtifact(t *testing.T, s *Server, sourceURL, kind, contentType, body string) *cache.Entry {
	t.Helper()
	ent, err := s.cache.PutBytes(cache.KeyFromURL(sourceURL), []byte(body), contentType, 600, cache.Meta{
		SourceURL: sourceURL,
		Kind:      kind,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ent
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestParsePositiveIntPackages(t *testing.T) {
	cases := map[string]int{
		"":     7,
		"  ":   7,
		"0":    7,
		"-3":   7,
		"abc":  7,
		"5":    5,
		" 12 ": 12,
	}
	for in, want := range cases {
		if got := parsePositiveInt(in, 7); got != want {
			t.Fatalf("parsePositiveInt(%q) = %d want %d", in, got, want)
		}
	}
}

func TestVersionGreaterPackages(t *testing.T) {
	if versionGreater("", "1.0") {
		t.Fatal("empty version must not be greater")
	}
	if !versionGreater("1.0", "") {
		t.Fatal("non-empty version should beat empty")
	}
	if !versionGreater("1.10", "1.9") {
		t.Fatal("semver compare failed")
	}
	if versionGreater("not-a-version-z", "not-a-version-a") != true {
		t.Fatal("fallback string compare failed")
	}
}

func TestRankedCatalogNamesOrderingAndCache(t *testing.T) {
	s := newPackageServer(t)
	s.catalogNames = []string{"django", "numpy", "pillow", "requests", "requests-oauthlib", "zope"}
	s.catalogNameSet = map[string]struct{}{}
	for _, n := range s.catalogNames {
		s.catalogNameSet[n] = struct{}{}
	}

	got := s.rankedCatalogNames("requests")
	want := []string{"requests", "requests-oauthlib"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ranked = %v want %v", got, want)
	}
	// 命中缓存后仍返回同样结果。
	if again := s.rankedCatalogNames("requests"); len(again) != len(want) {
		t.Fatalf("cached = %v", again)
	}
	// 单字符只做前缀，不做 contains。
	if got := s.rankedCatalogNames("o"); len(got) != 0 {
		t.Fatalf("single-char contains should be disabled: %v", got)
	}
	// 包含匹配：至少两个字符。
	if got := s.rankedCatalogNames("ll"); len(got) != 1 || got[0] != "pillow" {
		t.Fatalf("contains = %v", got)
	}
	if got := s.rankedCatalogNames("zzz"); len(got) != 0 {
		t.Fatalf("no match = %v", got)
	}
}

func TestRankedCatalogNamesCacheBounded(t *testing.T) {
	s := newPackageServer(t)
	for i := 0; i < searchCacheMaxEntries+10; i++ {
		s.rankedCatalogNames(strings.Repeat("x", 3) + string(rune('a'+i%26)) + time.Now().Format("150405.000"))
	}
	if len(s.searchCache) > searchCacheMaxEntries {
		t.Fatalf("cache unbounded: %d", len(s.searchCache))
	}
}

func TestSearchCatalogPagination(t *testing.T) {
	s := newPackageServer(t)
	s.catalogNames = []string{"a1", "a2", "a3", "a4", "a5"}
	s.catalogNameSet = map[string]struct{}{}
	for _, n := range s.catalogNames {
		s.catalogNameSet[n] = struct{}{}
	}
	names, total, size := s.searchCatalog("a", 2, 2)
	if total != 5 || size != 5 || len(names) != 2 || names[0] != "a3" || names[1] != "a4" {
		t.Fatalf("names=%v total=%d size=%d", names, total, size)
	}
	names, total, _ = s.searchCatalog("a", 9, 2)
	if total != 5 || len(names) != 0 {
		t.Fatalf("out of range names=%v total=%d", names, total)
	}
	// 非法分页参数回落到默认值。
	names, _, _ = s.searchCatalog("a", 0, 0)
	if len(names) != 5 {
		t.Fatalf("default pagination = %v", names)
	}
}

func TestEntryArtifactAndToPackageFile(t *testing.T) {
	if _, ok := entryArtifact(cache.Entry{Kind: "package"}); ok {
		t.Fatal("entry without source url should be skipped")
	}
	ent := cache.Entry{
		Key:         "k",
		SourceURL:   "https://files.example/requests-2.32.0-py3-none-any.whl",
		Kind:        "package",
		ContentType: "application/zip",
		Size:        42,
		TTLSeconds:  60,
		CreatedAt:   time.Unix(1700000000, 0),
		LastAccess:  time.Unix(1700000100, 0),
	}
	info, ok := entryArtifact(ent)
	if !ok || info.Name != "requests" || info.Version != "2.32.0" {
		t.Fatalf("info = %+v ok=%v", info, ok)
	}
	pf := toPackageFile(ent, info)
	if pf.Filename == "" || pf.Type != "wheel" || pf.Size != 42 || pf.TTLSeconds != 60 {
		t.Fatalf("file = %+v", pf)
	}
	if !strings.Contains(pf.CreatedAt, "2023-11-14") && !strings.Contains(pf.CreatedAt, "2023-11-15") {
		t.Fatalf("created_at = %q", pf.CreatedAt)
	}
}

func TestLocalPackageIndexAggregates(t *testing.T) {
	s := newPackageServer(t)
	putArtifact(t, s, "https://files.example/requests-2.31.0-py3-none-any.whl", "package", "application/zip", "a")
	putArtifact(t, s, "https://files.example/requests-2.32.0-py3-none-any.whl", "package", "application/zip", "bb")
	idx := putArtifact(t, s, "https://pypi.org/simple/requests/", "index", "text/html", "idxidx")

	index := s.localPackageIndex()
	sum, ok := index["requests"]
	if !ok || !sum.Cached || sum.FileCount != 2 || sum.TotalSize != 3 || len(sum.Versions) != 2 {
		t.Fatalf("summary = %+v", sum)
	}
	if !sum.HasIndex || sum.TotalSize == idx.Size && sum.Cached {
		// 有发行文件时不应把索引体积算进总量
		if sum.TotalSize != 3 {
			t.Fatalf("index size leaked into total: %+v", sum)
		}
	}

	// 只有索引：total_size 用索引体积展示占用。
	putArtifact(t, s, "https://pypi.org/simple/solo/", "index", "text/html", "solo-index")
	solo := s.localPackageIndex()["solo"]
	if solo.Cached || !solo.HasIndex || solo.TotalSize != int64(len("solo-index")) {
		t.Fatalf("solo = %+v", solo)
	}
}

func TestVersionsFromIndexEntry(t *testing.T) {
	if got := versionsFromIndexEntry(nil, cache.Entry{Key: "k"}); got != nil {
		t.Fatalf("nil cache = %v", got)
	}
	if got := versionsFromIndexEntry(&cache.Manager{}, cache.Entry{}); got != nil {
		t.Fatalf("empty key = %v", got)
	}
	s := newPackageServer(t)
	idx := putArtifact(t, s, "https://pypi.org/simple/requests/", "index", "text/html",
		`<a href="../../packages/ab/cd/requests-2.32.0-py3-none-any.whl">x</a>`+
			`<a href="../../packages/ab/cd/requests-2.31.0.tar.gz">y</a>`)
	got := versionsFromIndexEntry(s.cache, *idx)
	if len(got) != 2 {
		t.Fatalf("versions = %v", got)
	}
}

func TestListPackagesLocalPypi(t *testing.T) {
	s := newPackageServer(t)
	putArtifact(t, s, "https://files.example/requests-2.32.0-py3-none-any.whl", "package", "application/zip", "abc")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/packages?platform=pypi", nil)
	s.listPackages(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["mode"] != "local" {
		t.Fatalf("mode = %v", out["mode"])
	}
	pkgs, _ := out["packages"].([]any)
	if len(pkgs) != 1 {
		t.Fatalf("packages = %v", out["packages"])
	}
}

func TestListPackagesNonPypiLocal(t *testing.T) {
	s := newPackageServer(t)
	putArtifact(t, s, "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz", "package", "application/octet-stream", "tgz")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/packages?platform=npm&q=lodash", nil)
	s.listPackages(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	out := decodeJSON(t, rec)
	if out["platform"] != "npm" || out["mode"] != "local" {
		t.Fatalf("out = %v", out)
	}
}

func TestGetPackageErrorsAndLocalPypi(t *testing.T) {
	s := newPackageServer(t)
	rec := httptest.NewRecorder()
	s.getPackage(rec, httptest.NewRequest(http.MethodGet, "/api/v1/package", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing name status = %d", rec.Code)
	}

	putArtifact(t, s, "https://files.example/requests-2.32.0-py3-none-any.whl", "package", "application/zip", "abc")
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/package?platform=pypi&name=Requests&upstream=0", nil)
	s.getPackage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["name"] != "requests" || out["package_count"].(float64) != 1 || out["cached"] != true {
		t.Fatalf("out = %v", out)
	}
	if out["upstream"] != nil || out["upstream_error"] != "" {
		t.Fatalf("upstream should be disabled: %v", out)
	}
	if files, _ := out["files"].([]any); len(files) != 1 {
		t.Fatalf("files = %v", out["files"])
	}
}

func TestGetPackageUpstreamUnavailable(t *testing.T) {
	s := newPackageServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/package?name=requests", nil)
	s.getPackage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	out := decodeJSON(t, rec)
	if out["upstream_error"] != errNoDownloader.Error() {
		t.Fatalf("upstream_error = %v", out["upstream_error"])
	}
}

func TestGetPackageNonPypi(t *testing.T) {
	s := newPackageServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/package?platform=huggingface&name=repo", nil)
	s.getPackage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestDeletePackageEntryValidationAndSuccess(t *testing.T) {
	s := newPackageServer(t)
	rec := httptest.NewRecorder()
	s.deletePackageEntry(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/package", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing key status = %d", rec.Code)
	}

	ent := putArtifact(t, s, "https://files.example/foo-1.0.tar.gz", "package", "application/octet-stream", "x")
	rec = httptest.NewRecorder()
	s.deletePackageEntry(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/package?key="+ent.Key, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["deleted"] != true || out["key"] != ent.Key {
		t.Fatalf("out = %v", out)
	}
	if _, ok := s.cache.GetRaw(ent.Key); ok {
		t.Fatal("entry still present after delete")
	}
}

func TestFetchUpstreamVersionsWithoutDownloader(t *testing.T) {
	s := newPackageServer(t)
	if _, err := s.fetchUpstreamVersions(httptest.NewRequest(http.MethodGet, "/", nil), "requests"); err == nil {
		t.Fatal("expected downloader unavailable")
	}
}

func TestProbePackageExistsGuards(t *testing.T) {
	s := newPackageServer(t)
	if _, ok := s.probePackageExists(context.Background(), ""); ok {
		t.Fatal("empty name should fail")
	}
	if _, ok := s.probePackageExists(context.Background(), "requests"); ok {
		t.Fatal("nil downloader should fail")
	}
}
