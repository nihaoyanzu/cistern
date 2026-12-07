package goproxy

import (
	"strings"
	"testing"
)

func TestEscapePath(t *testing.T) {
	cases := map[string]string{
		"github.com/pkg/errors":             "github.com/pkg/errors",
		"github.com/Azure/azure-sdk-for-go": "github.com/!azure/azure-sdk-for-go",
		"Example.COM/Foo":                   "!example.!c!o!m/!foo",
		"gopkg.in/yaml.v3":                  "gopkg.in/yaml.v3",
		"a!b":                               "a!b", // 已转义字符不动（! 本身保留）
	}
	for in, want := range cases {
		got, err := EscapePath(in)
		if err != nil || got != want {
			t.Errorf("EscapePath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := EscapePath("  "); err == nil {
		t.Fatal("empty path should fail")
	}
}

func TestEscapeVersion(t *testing.T) {
	got, err := EscapeVersion("v1.0.0-RC1")
	if err != nil || got != "v1.0.0-!r!c1" {
		t.Fatalf("EscapeVersion = %q, %v", got, err)
	}
	if _, err := EscapeVersion(""); err == nil {
		t.Fatal("empty version should fail")
	}
}

func TestModuleProxyURLs(t *testing.T) {
	info, mod, zip, lookup, err := ModuleProxyURLs(
		"https://proxy.golang.org", "https://sum.golang.org",
		"github.com/Azure/azure-sdk-for-go", "v1.0.0",
	)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := "https://proxy.golang.org/github.com/!azure/azure-sdk-for-go/@v/v1.0.0"
	if info != wantPrefix+".info" || mod != wantPrefix+".mod" || zip != wantPrefix+".zip" {
		t.Fatalf("urls = %q %q %q", info, mod, zip)
	}
	if lookup != "https://sum.golang.org/lookup/github.com/!azure/azure-sdk-for-go@v1.0.0" {
		t.Fatalf("lookup = %q", lookup)
	}

	// goproxy.cn 风格 sum 上游：保留 /sumdb/<db> 前缀
	_, _, _, lookup, err = ModuleProxyURLs(
		"https://goproxy.cn", "https://goproxy.cn",
		"github.com/pkg/errors", "v0.9.1",
	)
	if err != nil {
		t.Fatal(err)
	}
	if lookup != "https://goproxy.cn/sumdb/sum.golang.org/lookup/github.com/pkg/errors@v0.9.1" {
		t.Fatalf("cn lookup = %q", lookup)
	}

	// 空上游 → 错误（不能拼出相对路径去请求）
	if _, err := PrefetchLookupURL("", "github.com/pkg/errors", "v0.9.1"); err == nil {
		t.Fatal("empty sumdb upstream should fail")
	}
	if _, _, _, _, err := ModuleProxyURLs("", "", "x", "v1.0.0"); err != nil {
		// 模块上游为空时仍会拼出相对前缀；这里只要求 PrefetchLookupURL 报错
		if !strings.Contains(err.Error(), "sumdb") {
			t.Fatalf("unexpected err: %v", err)
		}
	}
}

func TestSumDBFetchURL(t *testing.T) {
	if got := SumDBFetchURL("https://sum.golang.org", "/sumdb/sum.golang.org/supported"); got != "" {
		t.Fatalf("supported should map to empty (local probe): %q", got)
	}
	if got := SumDBFetchURL("https://sum.golang.org", "/sumdb/sum.golang.org/lookup/a@v1"); got != "https://sum.golang.org/lookup/a@v1" {
		t.Fatalf("official sumdb = %q", got)
	}
	if got := SumDBFetchURL("https://goproxy.cn", "/sumdb/sum.golang.org/lookup/a@v1"); got != "https://goproxy.cn/sumdb/sum.golang.org/lookup/a@v1" {
		t.Fatalf("cn sumdb = %q", got)
	}
	if got := SumDBFetchURL("", "/sumdb/x/lookup/a"); got != "" {
		t.Fatalf("empty base = %q", got)
	}
}

func TestPathClassification(t *testing.T) {
	if !IsGoproxyPath("/github.com/pkg/errors/@v/v0.9.1.zip") {
		t.Fatal("module path not recognised")
	}
	if !IsGoproxyPath("/github.com/pkg/errors/@latest") {
		t.Fatal("@latest not recognised")
	}
	if !IsGoproxyPath("/sumdb/sum.golang.org/lookup/x") {
		t.Fatal("sumdb path not recognised")
	}
	if IsGoproxyPath("/react") || IsGoproxyPath("/@latest") {
		t.Fatal("unrelated path accepted")
	}

	if !IsPackagePath("/github.com/pkg/errors/@v/v0.9.1.ZIP") {
		t.Fatal("uppercase .ZIP should be treated as package")
	}
	if IsPackagePath("/github.com/pkg/errors/@v/v0.9.1.info") {
		t.Fatal(".info is metadata, not package")
	}
	if IsPackagePath("/github.com/pkg/errors/@v/v0.9.1.zip.sha256") {
		t.Fatal("checksum file should not be a package")
	}

	if !IsIndexPath("/github.com/pkg/errors/@v/list") || !IsIndexPath("/github.com/pkg/errors/@v/v0.9.1.info") || !IsIndexPath("/github.com/pkg/errors/@latest") {
		t.Fatal("index path not recognised")
	}
	if IsIndexPath("/github.com/pkg/errors/@v/v0.9.1.zip") {
		t.Fatal("zip misclassified as index")
	}
	if IsIndexPath("/sumdb/sum.golang.org/supported") {
		t.Fatal("supported handled by local probe, not index")
	}
	if !IsIndexPath("/sumdb/sum.golang.org/lookup/x") {
		t.Fatal("sumdb lookup should be index")
	}

	if !IsGoproxyArtifactURL("https://proxy.golang.org/github.com/pkg/errors/@v/v0.9.1.zip") {
		t.Fatal("artifact URL not recognised")
	}
	if IsGoproxyArtifactURL("https://example.com/foo") {
		t.Fatal("unrelated artifact URL accepted")
	}
}

func TestDetectContentType(t *testing.T) {
	cases := []struct {
		path, upCT, want string
	}{
		{"/x/@v/v1.info", "", "application/json"},
		{"/x/@latest", "", "application/json"},
		{"/x/@v/v1.info", "application/json; charset=utf-8", "application/json"},
		{"/x/@v/v1.mod", "text/html", "text/plain; charset=utf-8"},
		{"/x/@v/v1.zip", "application/octet-stream", "application/zip"},
		{"/x/@v/list", "", "text/plain; charset=utf-8"},
		{"/sumdb/sum.golang.org/lookup/x", "", "text/plain; charset=utf-8"},
		{"/other", "text/plain", "text/plain"},
	}
	for _, c := range cases {
		if got := DetectContentType(c.path, c.upCT, []byte("plain")); got != c.want {
			t.Errorf("DetectContentType(%q, %q) = %q, want %q", c.path, c.upCT, got, c.want)
		}
	}
	// 无上游 Content-Type 时按 body 嗅探
	if got := DetectContentType("/other", "", []byte(`{"a":1}`)); got != "application/json" {
		t.Fatalf("json sniff = %q", got)
	}
	if got := DetectContentType("/other", "", []byte("plain")); got != "text/plain; charset=utf-8" {
		t.Fatalf("plain sniff = %q", got)
	}
}

func TestIndexETag(t *testing.T) {
	a := IndexETag([]byte("a"))
	b := IndexETag([]byte("b"))
	if a == b || !strings.HasPrefix(a, `"`) || !strings.HasSuffix(a, `"`) {
		t.Fatalf("etags = %q %q", a, b)
	}
	if a != IndexETag([]byte("a")) {
		t.Fatal("etag not stable")
	}
}
