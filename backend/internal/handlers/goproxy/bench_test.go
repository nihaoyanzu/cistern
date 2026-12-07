package goproxy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func BenchmarkEscapePath(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := EscapePath("github.com/MyOrg/MyRepo/v2"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEscapeVersion(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := EscapeVersion("v1.2.3-pre+meta.1"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseModuleRef(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := ParseModuleRef("github.com/foo/bar/v2@v2.3.4"); !ok {
			b.Fatal("parse failed")
		}
	}
}

func BenchmarkModuleProxyURLs(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, _, _, err := ModuleProxyURLs("https://goproxy.cn", "https://sum.golang.org", "github.com/foo/bar", "v1.2.3"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDetectContentType64K(b *testing.B) {
	body := bytes.Repeat([]byte(strings.Repeat("a", 64)), 1024)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = DetectContentType("/github.com/foo/bar/@v/v1.2.3.info", "", body)
	}
}

func BenchmarkIndexETag64K(b *testing.B) {
	body := bytes.Repeat([]byte(strings.Repeat("a", 64)), 1024)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = IndexETag(body)
	}
}

func BenchmarkParseGoMod(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("module example.com/app\n\ngo 1.22\n\nrequire (\n")
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&sb, "\tgithub.com/org/mod%d v1.%d.0\n", i, i)
	}
	sb.WriteString(")\n")
	text := sb.String()
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if refs, _ := ParseGoMod(text); len(refs) == 0 {
			b.Fatal("no refs")
		}
	}
}

func BenchmarkParseGoSum(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&sb, "github.com/org/mod%d v1.%d.0 h1:%s=\ngithub.com/org/mod%d v1.%d.0/go.mod h1:%s=\n",
			i, i, strings.Repeat("a", 43), i, i, strings.Repeat("b", 43))
	}
	text := sb.String()
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if refs, _ := ParseGoSum(text); len(refs) == 0 {
			b.Fatal("no refs")
		}
	}
}
