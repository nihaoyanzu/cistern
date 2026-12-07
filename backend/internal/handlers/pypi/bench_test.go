package pypi

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func benchConfig() config.Config {
	return config.Config{
		Server: config.ServerConfig{PublicHost: "mirror.local:8080"},
		Platforms: map[string]config.PlatformConfig{
			"pypi": {
				Enabled:      true,
				Upstream:     "https://pypi.org/simple",
				FileUpstream: "https://files.pythonhosted.org",
			},
		},
	}
}

func buildHTMLIndex(n int) []byte {
	var b bytes.Buffer
	b.WriteString("<!DOCTYPE html><html><body>\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b,
			`<a href="https://files.pythonhosted.org/packages/ab/cd/pkg-%d-%d.0-py3-none-any.whl#sha256=%064x" data-requires-python="&gt;=3.8">pkg-%d-%d.0-py3-none-any.whl</a><br/>`+"\n",
			i/100, i, i, i/100, i)
	}
	b.WriteString("</body></html>")
	return b.Bytes()
}

func buildJSONIndex(n int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"meta":{"api-version":"1.0"},"files":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"filename":"pkg-%d.whl","url":"https://files.pythonhosted.org/packages/ab/cd/pkg-%d.whl#sha256=%064x","hashes":{"sha256":"%064x"},"requires-python":">=3.8"}`,
			i, i, i, i)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkRewriteURLsHTML2000(b *testing.B) {
	body := buildHTMLIndex(2000)
	cfg := benchConfig()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RewriteURLs(body, "text/html; charset=utf-8", cfg)
	}
}

func BenchmarkRewriteURLsJSON2000(b *testing.B) {
	body := buildJSONIndex(2000)
	cfg := benchConfig()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RewriteURLs(body, "application/vnd.pypi.simple.v1+json", cfg)
	}
}

func BenchmarkRewriteURLsPassthrough(b *testing.B) {
	body := bytes.Repeat([]byte("x"), 64<<10)
	cfg := benchConfig()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := RewriteURLs(body, "application/octet-stream", cfg); len(got) != len(body) {
			b.Fatal("passthrough modified body")
		}
	}
}

func BenchmarkExtractArtifactRefs2000(b *testing.B) {
	body := buildHTMLIndex(2000)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ExtractArtifactRefs(body, "https://pypi.org/simple/pkg/")
	}
}

func BenchmarkParseRequirement(b *testing.B) {
	raw := "requests[security,socks]>=2.28.0,<3.0; python_version >= '3.8' and extra == 'dev'"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseRequirement(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseVersion(b *testing.B) {
	versions := []string{"1.2.3", "2.0.0rc1", "1.0.dev3", "2024.10.1+local.1", "3.4.5.post2"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseVersion(versions[i%len(versions)]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompareVersions(b *testing.B) {
	a, err := ParseVersion("1.2.3rc2.post1")
	if err != nil {
		b.Fatal(err)
	}
	c, err := ParseVersion("1.2.3")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Compare(a, c)
	}
}

func BenchmarkSelectFiles500(b *testing.B) {
	var urls []string
	for i := 0; i < 500; i++ {
		urls = append(urls, fmt.Sprintf(
			"https://files.pythonhosted.org/packages/ab/cd/pkg-1.%d.0-py3-none-any.whl#sha256=%064x", i, i))
	}
	req, err := ParseRequirement("pkg>=1.100.0")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := SelectFiles(urls, req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkHTMLSimpleToJSON(b *testing.B) {
	body := buildHTMLIndex(1000)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := HTMLSimpleToJSON(body, "https://pypi.org/simple/pkg/"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkIndexETag64K(b *testing.B) {
	body := bytes.Repeat([]byte(strings.Repeat("a", 64)), 1024)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = IndexETag(body, "http://mirror.local")
	}
}
