package api

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/blake2b"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/gitsha1"
)

func TestPyPIVerifyDetectsCorruptStoredFile(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data := []byte("right")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	src := filepath.Join(t.TempDir(), "wheel.whl")
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Put("pypi:test-wheel", src, "application/octet-stream", 0, cache.Meta{
		SourceURL: "https://example.invalid/packages/ab/cd/pkg-1.0-py3-none-any.whl",
		Kind:      "package", Digest: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{cache: manager}
	if item := server.verifyCacheEntry(context.Background(), *entry); item.Status != "valid" {
		t.Fatalf("valid file status = %q", item.Status)
	}
	if err := os.WriteFile(entry.FilePath, []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	if item := server.verifyCacheEntry(context.Background(), *entry); item.Status != "invalid" || !item.RecommendedDelete {
		t.Fatalf("corrupt file result = %#v", item)
	}
	if err := os.Remove(entry.FilePath); err != nil {
		t.Fatal(err)
	}
	if item := server.verifyCacheEntry(context.Background(), *entry); item.Status != "missing" || !item.RecommendedDelete {
		t.Fatalf("missing file result = %#v", item)
	}
}

func TestPyPIDuplicatesPreferCurrentSourceAndKeepConflicts(t *testing.T) {
	const digest = "aabb"
	items := []cacheVerifyItem{
		{Key: "old", Platform: "pypi", Name: "pkg", Version: "1.0", Filename: "pkg-1.0-py3-none-any.whl", SourceURL: "https://mirrors.aliyun.com/pypi/packages/ab/cd/pkg-1.0-py3-none-any.whl", ActualSHA256: digest, Status: "valid"},
		{Key: "current", Platform: "pypi", Name: "pkg", Version: "1.0", Filename: "pkg-1.0-py3-none-any.whl", SourceURL: "https://pypi.tuna.tsinghua.edu.cn/packages/ab/cd/pkg-1.0-py3-none-any.whl", ActualSHA256: digest, Status: "valid"},
	}
	entries := []cache.Entry{{Key: "old", LastAccess: time.Now()}, {Key: "current", LastAccess: time.Now().Add(-time.Hour)}}
	classifyVerifyDuplicates(items, entries, map[string]string{"pypi": "https://pypi.tuna.tsinghua.edu.cn"})
	if items[0].Status != "duplicate" || !items[0].RecommendedDelete || items[0].DuplicateOf != "current" {
		t.Fatalf("old mirror result = %#v", items[0])
	}
	if items[1].RecommendedDelete {
		t.Fatal("recommended deleting current source")
	}
	items[0].Status, items[0].RecommendedDelete, items[0].DuplicateOf = "valid", false, ""
	items[1].Status = "unverified"
	classifyVerifyDuplicates(items, entries, map[string]string{"pypi": "https://pypi.tuna.tsinghua.edu.cn"})
	if items[0].RecommendedDelete || !items[1].RecommendedDelete {
		t.Fatalf("trusted digest must be kept over current source: %#v", items)
	}
	items[0].Status, items[0].RecommendedDelete, items[0].DuplicateOf = "valid", false, ""
	items[1].Status, items[1].RecommendedDelete, items[1].DuplicateOf = "valid", false, ""
	items[1].ActualSHA256 = "different"
	classifyVerifyDuplicates(items, entries, map[string]string{"pypi": "https://pypi.tuna.tsinghua.edu.cn"})
	if !items[0].ContentConflict || !items[1].ContentConflict || items[0].RecommendedDelete || items[1].RecommendedDelete {
		t.Fatalf("conflicting content was suggested for deletion: %#v", items)
	}
}

func TestBulkDeleteRemovesMissingFileMetadata(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	src := filepath.Join(t.TempDir(), "wheel.whl")
	if err := os.WriteFile(src, []byte("wheel"), 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Put("missing-key", src, "application/octet-stream", 0, cache.Meta{SourceURL: "https://example.test/packages/wheel.whl", Kind: "package"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(entry.FilePath); err != nil {
		t.Fatal(err)
	}
	server := &Server{cache: manager}
	request := httptest.NewRequest("POST", "/api/v1/packages/entries/delete", bytes.NewBufferString(`{"keys":["missing-key"]}`))
	response := httptest.NewRecorder()
	server.deletePackageEntries(response, request)
	if response.Code != 200 {
		t.Fatalf("delete status %d: %s", response.Code, response.Body.String())
	}
	if _, ok := manager.GetRaw("missing-key"); ok {
		t.Fatal("missing file metadata was retained")
	}
}

func TestPyPIVerifyKeysReturnsIssuesAndSuggested(t *testing.T) {
	server := &Server{verifyReport: cacheVerifyReport{
		State: "completed", IssueTotal: 3,
		Items: []cacheVerifyItem{
			{Key: "valid", Status: "valid"},
			{Key: "bad", Status: "invalid", RecommendedDelete: true, Size: 10, CreatedAt: time.Unix(100, 0)},
			{Key: "dup", Status: "duplicate", RecommendedDelete: true, Size: 20},
			{Key: "plain", Status: "unverified", Size: 30},
		},
	}}
	request := httptest.NewRequest("GET", "/api/v1/cache/pypi/verify/keys?suggested=1", nil)
	response := httptest.NewRecorder()
	server.getCacheVerifyKeys(response, request)
	if response.Code != 200 {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		State string            `json:"state"`
		Total int               `json:"total"`
		Keys  []cacheVerifyItem `json:"keys"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.State != "completed" || payload.Total != 2 || len(payload.Keys) != 2 {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if payload.Keys[0].Key != "bad" || payload.Keys[0].Size != 10 || payload.Keys[0].CreatedAt.Unix() != 100 {
		t.Fatalf("key metadata lost: %+v", payload.Keys[0])
	}
	if payload.Keys[1].Key != "dup" {
		t.Fatalf("unexpected key order: %+v", payload.Keys)
	}
}

func TestDeletePackagesRemovesOnlySelectedPackage(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	put := func(key, sourceURL string) {
		file := filepath.Join(t.TempDir(), "wheel.whl")
		if err := os.WriteFile(file, []byte("wheel-"+key), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Put(key, file, "application/octet-stream", 0, cache.Meta{SourceURL: sourceURL, Kind: "package"}); err != nil {
			t.Fatal(err)
		}
	}
	put("a-1", "https://files.pythonhosted.org/packages/ab/cd/pkg_a-1.0-py3-none-any.whl")
	put("a-idx", "https://pypi.org/simple/pkg-a/")
	put("b-1", "https://files.pythonhosted.org/packages/ef/gh/pkg_b-2.0-py3-none-any.whl")

	server := &Server{cache: manager}
	request := httptest.NewRequest("POST", "/api/v1/packages/delete", bytes.NewBufferString(`{"platform":"pypi","names":["pkg-a"]}`))
	response := httptest.NewRecorder()
	server.deletePackages(response, request)
	if response.Code != 200 {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	var result struct {
		Deleted int `json:"deleted"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Deleted != 2 {
		t.Fatalf("deleted = %d, want 2", result.Deleted)
	}
	if _, ok := manager.GetRaw("a-1"); ok {
		t.Fatal("selected package file was retained")
	}
	if _, ok := manager.GetRaw("a-idx"); ok {
		t.Fatal("selected package index was retained")
	}
	if _, ok := manager.GetRaw("b-1"); !ok {
		t.Fatal("unselected package file was deleted")
	}
}

func TestDeletePackagesRejectsEmptySelection(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := &Server{cache: manager}
	request := httptest.NewRequest("POST", "/api/v1/packages/delete", bytes.NewBufferString(`{"platform":"pypi","names":[]}`))
	response := httptest.NewRecorder()
	server.deletePackages(response, request)
	if response.Code != 400 {
		t.Fatalf("empty selection status = %d, want 400", response.Code)
	}
}

func TestPyPIVerifyPagesIssuesWithoutSendingFullReport(t *testing.T) {
	server := &Server{verifyReport: cacheVerifyReport{
		State: "completed", IssueTotal: 3,
		Items: []cacheVerifyItem{
			{Key: "valid", Status: "valid"},
			{Key: "first", Status: "invalid"},
			{Key: "second", Status: "duplicate"},
			{Key: "third", Status: "unverified"},
		},
	}}
	request := httptest.NewRequest("GET", "/api/v1/cache/pypi/verify?issues=1&page=2&page_size=2", nil)
	response := httptest.NewRecorder()
	server.getCacheVerify(response, request)
	if response.Code != 200 {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	var report cacheVerifyReport
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.IssueTotal != 3 || report.Page != 2 || len(report.Items) != 1 || report.Items[0].Key != "third" {
		t.Fatalf("unexpected page: %+v", report)
	}
}

func TestVerifyCacheEntrySupportsSRIDigest(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data := []byte("npm tarball bytes")
	sum := sha512.Sum512(data)
	sri := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	src := "https://registry.npmjs.org/npm-sri-verify-test/-/npm-sri-verify-test-1.0.0.tgz"
	downloader.RememberIntegrity(src, sri)
	file := filepath.Join(t.TempDir(), "npm-sri-verify-test-1.0.0.tgz")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Put("npm:pkg:"+src, file, "application/octet-stream", 0, cache.Meta{
		SourceURL: src,
		Kind:      "package",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{cache: manager}
	item := server.verifyCacheEntry(context.Background(), *entry)
	if item.Status != "valid" || item.ExpectedSHA256 != sri || item.Platform != "npm" {
		t.Fatalf("SRI verify item = %#v", item)
	}
	if err := os.WriteFile(entry.FilePath, []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if item := server.verifyCacheEntry(context.Background(), *entry); item.Status != "invalid" {
		t.Fatalf("tampered SRI file status = %q", item.Status)
	}
}

func TestVerifyCacheEntryUsesUpstreamDigestForHF(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data := []byte("hf weights")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	src := "https://huggingface.co/org-hf/repo-hf/resolve/main/weights.bin"
	file := filepath.Join(t.TempDir(), "weights.bin")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Put("hf:pkg:weights", file, "application/octet-stream", 0, cache.Meta{
		SourceURL:      src,
		Kind:           "package",
		UpstreamDigest: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{cache: manager}
	item := server.verifyCacheEntry(context.Background(), *entry)
	if item.Status != "valid" || item.ExpectedSHA256 != digest {
		t.Fatalf("HF upstream digest item = %#v", item)
	}
	if err := os.WriteFile(entry.FilePath, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if item := server.verifyCacheEntry(context.Background(), *entry); item.Status != "invalid" || !item.RecommendedDelete {
		t.Fatalf("HF tampered item = %#v", item)
	}
}

func TestVerifyPlatformFilter(t *testing.T) {
	cases := map[string]string{
		"":     "",
		"all":  "",
		"hf":   "huggingface",
		"go":   "goproxy",
		"npm":  "npm",
		"PyPI": "pypi",
	}
	for input, want := range cases {
		if got := verifyPlatformFilter(input); got != want {
			t.Fatalf("verifyPlatformFilter(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestVerifyIdentitySeparatesModules(t *testing.T) {
	a := cacheVerifyItem{Platform: "npm", Name: "pkg", Version: "1.0", Filename: "pkg-1.0.tgz"}
	b := cacheVerifyItem{Platform: "maven", Name: "pkg", Version: "1.0", Filename: "pkg-1.0.tgz"}
	if verifyIdentity(a) == verifyIdentity(b) {
		t.Fatal("identity collided across modules")
	}
	if verifyIdentity(cacheVerifyItem{}) != "" {
		t.Fatal("empty item should have empty identity")
	}
}

func TestVerifyCacheEntrySupportsSHA1Reference(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data := []byte("maven jar bytes")
	sum1 := sha1.Sum(data)
	src := "https://repo1.maven.org/maven2/com/acme/sha1-test/1.0/sha1-test-1.0.jar"
	downloader.RememberDigestValue(src, "sha1:"+hex.EncodeToString(sum1[:]))
	file := filepath.Join(t.TempDir(), "sha1-test-1.0.jar")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Put("maven:pkg:sha1-test", file, "application/java-archive", 0, cache.Meta{
		SourceURL: src,
		Kind:      "package",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{cache: manager}
	item := server.verifyCacheEntry(context.Background(), *entry)
	if item.Status != "valid" || !strings.HasPrefix(item.ExpectedSHA256, "sha1:") {
		t.Fatalf("sha1 verify item = %#v", item)
	}
}

func TestVerifyCacheEntryUsesPyPIPathBlake2b(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data := []byte("pypi content-addressed wheel")
	h, err := blake2b.New256(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = h.Write(data)
	pathSum := hex.EncodeToString(h.Sum(nil))
	src := "http://mirrors.aliyun.com/pypi/packages/" + pathSum[0:2] + "/" + pathSum[2:4] + "/" + pathSum[4:] + "/demo-1.0-py3-none-any.whl"
	file := filepath.Join(t.TempDir(), "demo.whl")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	// 模拟「客户端没经过 /simple 索引」：条目无入库摘要，digests 表也没有记录
	entry, err := manager.Put("pypi:pkg:demo", file, "application/octet-stream", 0, cache.Meta{
		SourceURL: src,
		Kind:      "package",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{cache: manager}
	item := server.verifyCacheEntry(context.Background(), *entry)
	if item.Status != "valid" || item.ExpectedSHA256 != "blake2b:"+pathSum {
		t.Fatalf("path digest verify item = %#v", item)
	}

	// 内容被篡改时必须报 invalid 并建议删除
	if err := os.WriteFile(entry.FilePath, []byte("corrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	item = server.verifyCacheEntry(context.Background(), *entry)
	if item.Status != "invalid" || !item.RecommendedDelete {
		t.Fatalf("corrupt content-addressed file = %#v", item)
	}
}

func TestVerifyCacheEntryBackfillsMissingDigest(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data := []byte("scan should backfill the digest")
	h, err := blake2b.New256(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = h.Write(data)
	pathSum := hex.EncodeToString(h.Sum(nil))
	src := "http://mirrors.aliyun.com/pypi/packages/" + pathSum[0:2] + "/" + pathSum[2:4] + "/" + pathSum[4:] + "/demo-2.0-py3-none-any.whl"
	file := filepath.Join(t.TempDir(), "demo2.whl")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Put("pypi:pkg:demo2", file, "application/octet-stream", 0, cache.Meta{
		SourceURL: src,
		Kind:      "package",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{cache: manager}
	if item := server.verifyCacheEntry(context.Background(), *entry); item.Status != "valid" {
		t.Fatalf("status = %q", item.Status)
	}
	// 扫描通过后应把 sha256 回填进条目，下次命中/扫描不必再依赖路径或索引
	updated, ok := manager.Get(entry.Key)
	if !ok || updated.Digest == "" {
		t.Fatalf("digest not backfilled: %#v", updated)
	}
	sum := sha256.Sum256(data)
	if updated.Digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("backfilled digest = %q", updated.Digest)
	}
	// 回填后即使路径摘要算不出来（例如换了私有源布局），扫描依旧是 valid
	again := *updated
	again.SourceURL = "https://private.example/packages/demo2.whl"
	if item := server.verifyCacheEntry(context.Background(), again); item.Status != "valid" {
		t.Fatalf("verify after backfill = %#v", item)
	}
}

func TestVerifyCacheEntryGitSHA1HeadDigest(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data := []byte(`{"hidden_size":768}`)
	file := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	blobID, err := gitsha1.File(file)
	if err != nil {
		t.Fatal(err)
	}
	// HF 非 LFS 文件：下载时由上游 ETag 得到 git blob 对象 ID，落成 UpstreamDigest
	entry, err := manager.Put("hf:pkg:cfg", file, "application/json", 0, cache.Meta{
		SourceURL:      "https://hf.example/bert/resolve/main/config.json",
		Kind:           "package",
		UpstreamDigest: "git-sha1:" + blobID,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{cache: manager}
	if item := server.verifyCacheEntry(context.Background(), *entry); item.Status != "valid" {
		t.Fatalf("status = %q (%s)", item.Status, item.Error)
	}
	// 内容被改后必须判 invalid（git 对象头参与计算，普通 sha1 换不来这个结论）
	tampered := filepath.Join(t.TempDir(), "tampered.json")
	if err := os.WriteFile(tampered, []byte(`{"hidden_size":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bad, err := manager.Put("hf:pkg:cfg2", tampered, "application/json", 0, cache.Meta{
		SourceURL:      "https://hf.example/bert/resolve/main/config2.json",
		Kind:           "package",
		UpstreamDigest: "git-sha1:" + blobID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if item := server.verifyCacheEntry(context.Background(), *bad); item.Status != "invalid" {
		t.Fatalf("tampered status = %q", item.Status)
	}
}
