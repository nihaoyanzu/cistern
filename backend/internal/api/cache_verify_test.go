package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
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
	if item := server.verifyPyPIEntry(context.Background(), *entry); item.Status != "valid" {
		t.Fatalf("valid file status = %q", item.Status)
	}
	if err := os.WriteFile(entry.FilePath, []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	if item := server.verifyPyPIEntry(context.Background(), *entry); item.Status != "invalid" || !item.RecommendedDelete {
		t.Fatalf("corrupt file result = %#v", item)
	}
	if err := os.Remove(entry.FilePath); err != nil {
		t.Fatal(err)
	}
	if item := server.verifyPyPIEntry(context.Background(), *entry); item.Status != "missing" || !item.RecommendedDelete {
		t.Fatalf("missing file result = %#v", item)
	}
}

func TestPyPIDuplicatesPreferCurrentSourceAndKeepConflicts(t *testing.T) {
	const digest = "aabb"
	items := []pypiVerifyItem{
		{Key: "old", SourceURL: "https://mirrors.aliyun.com/pypi/packages/ab/cd/pkg-1.0-py3-none-any.whl", ActualSHA256: digest, Status: "valid"},
		{Key: "current", SourceURL: "https://pypi.tuna.tsinghua.edu.cn/packages/ab/cd/pkg-1.0-py3-none-any.whl", ActualSHA256: digest, Status: "valid"},
	}
	entries := []cache.Entry{{Key: "old", LastAccess: time.Now()}, {Key: "current", LastAccess: time.Now().Add(-time.Hour)}}
	classifyPyPIDuplicates(items, entries, "https://pypi.tuna.tsinghua.edu.cn")
	if items[0].Status != "duplicate" || !items[0].RecommendedDelete || items[0].DuplicateOf != "current" {
		t.Fatalf("old mirror result = %#v", items[0])
	}
	if items[1].RecommendedDelete {
		t.Fatal("recommended deleting current source")
	}
	items[0].Status, items[0].RecommendedDelete, items[0].DuplicateOf = "valid", false, ""
	items[1].Status = "unverified"
	classifyPyPIDuplicates(items, entries, "https://pypi.tuna.tsinghua.edu.cn")
	if items[0].RecommendedDelete || !items[1].RecommendedDelete {
		t.Fatalf("trusted digest must be kept over current source: %#v", items)
	}
	items[0].Status, items[0].RecommendedDelete, items[0].DuplicateOf = "valid", false, ""
	items[1].Status, items[1].RecommendedDelete, items[1].DuplicateOf = "valid", false, ""
	items[1].ActualSHA256 = "different"
	classifyPyPIDuplicates(items, entries, "https://pypi.tuna.tsinghua.edu.cn")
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

func TestPyPIVerifyPagesIssuesWithoutSendingFullReport(t *testing.T) {
	server := &Server{verifyReport: pypiVerifyReport{
		State: "completed", IssueTotal: 3,
		Items: []pypiVerifyItem{
			{Key: "valid", Status: "valid"},
			{Key: "first", Status: "invalid"},
			{Key: "second", Status: "duplicate"},
			{Key: "third", Status: "unverified"},
		},
	}}
	request := httptest.NewRequest("GET", "/api/v1/cache/pypi/verify?issues=1&page=2&page_size=2", nil)
	response := httptest.NewRecorder()
	server.getPyPIVerify(response, request)
	if response.Code != 200 {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	var report pypiVerifyReport
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.IssueTotal != 3 || report.Page != 2 || len(report.Items) != 1 || report.Items[0].Key != "third" {
		t.Fatalf("unexpected page: %+v", report)
	}
}
