package pypi

import (
	"strings"
	"testing"
)

func TestIndexFoldASCII(t *testing.T) {
	if got := indexFoldASCII([]byte("xxHREF=yy"), "href="); got != 2 {
		t.Fatalf("index = %d", got)
	}
	if got := indexFoldASCII([]byte("no match"), "HREF="); got != -1 {
		t.Fatalf("index = %d", got)
	}
	if got := indexFoldASCII(nil, ""); got != 0 {
		t.Fatalf("empty needle = %d", got)
	}
	if !equalFoldASCII([]byte("aBc"), "AbC") || equalFoldASCII([]byte("abc"), "abd") || equalFoldASCII([]byte("ab"), "abc") {
		t.Fatal("equalFoldASCII mismatch")
	}
}

func TestInjectWheelMetadataCases(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "basic",
			in:   `<a href="pkg-1.0.whl">pkg</a>`,
			want: `<a href="pkg-1.0.whl" data-dist-info-metadata="true">pkg</a>`,
		},
		{
			name: "fragment",
			in:   `<a href="pkg-1.0.whl#sha256=abc">pkg</a>`,
			want: `<a href="pkg-1.0.whl#sha256=abc" data-dist-info-metadata="true">pkg</a>`,
		},
		{
			name: "single quotes",
			in:   `<a href='pkg-1.0.whl'>pkg</a>`,
			want: `<a href='pkg-1.0.whl' data-dist-info-metadata="true">pkg</a>`,
		},
		{
			name: "uppercase tag and attr",
			in:   `<A HREF="pkg-1.0.WHL">pkg</A>`,
			want: `<A HREF="pkg-1.0.WHL" data-dist-info-metadata="true">pkg</A>`,
		},
		{
			name: "already dist-info",
			in:   `<a href="pkg.whl" data-dist-info-metadata="true">pkg</a>`,
			want: `<a href="pkg.whl" data-dist-info-metadata="true">pkg</a>`,
		},
		{
			name: "already core-metadata",
			in:   `<a href="pkg.whl" data-core-metadata="sha256=1">pkg</a>`,
			want: `<a href="pkg.whl" data-core-metadata="sha256=1">pkg</a>`,
		},
		{
			name: "sdist untouched",
			in:   `<a href="pkg-1.0.tar.gz">pkg</a>`,
			want: `<a href="pkg-1.0.tar.gz">pkg</a>`,
		},
		{
			name: "anchor without href",
			in:   `<a name="top">top</a>`,
			want: `<a name="top">top</a>`,
		},
		{
			name: "not an anchor tag",
			in:   `<abbr href="pkg.whl">x</abbr>`,
			want: `<abbr href="pkg.whl">x</abbr>`,
		},
		{
			name: "trailing space before gt",
			in:   `<a href="pkg.whl" >pkg</a>`,
			want: `<a href="pkg.whl" data-dist-info-metadata="true" >pkg</a>`,
		},
		{
			name: "gt inside quoted attribute",
			in:   `<a title="a>b" href="pkg.whl">pkg</a>`,
			want: `<a title="a>b" href="pkg.whl" data-dist-info-metadata="true">pkg</a>`,
		},
		{
			name: "unterminated tag",
			in:   `<a href="pkg.whl"`,
			want: `<a href="pkg.whl"`,
		},
		{
			name: "multiple anchors",
			in:   `<a href="a.whl">a</a><a href="b.tar.gz">b</a><a href="c.whl#x">c</a>`,
			want: `<a href="a.whl" data-dist-info-metadata="true">a</a><a href="b.tar.gz">b</a><a href="c.whl#x" data-dist-info-metadata="true">c</a>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(injectWheelMetadata([]byte(tc.in))); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestUnescapeRequiresPythonAttrs(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`<a data-requires-python="&gt;=3.8">`, `<a data-requires-python=">=3.8">`},
		{`<a data-requires-python='&lt;4'>`, `<a data-requires-python='<4'>`},
		{`<a data-requires-python=">=3.8">`, `<a data-requires-python=">=3.8">`},
		{`<a data-requires-python="">`, `<a data-requires-python="">`},
		{`<a data-requires-python="a&amp;b">`, `<a data-requires-python="a&b">`},
		{`<a data-requires-python="&gt;=3.8" data-requires-python="&lt;4">`, `<a data-requires-python=">=3.8" data-requires-python="<4">`},
		{`<a data-requires-python="unterminated`, `<a data-requires-python="unterminated`},
		{`<a data-requires-python=>`, `<a data-requires-python=>`},
	}
	for _, tc := range cases {
		if got := string(unescapeRequiresPythonAttrs([]byte(tc.in))); got != tc.want {
			t.Fatalf("in  %q\ngot %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

func TestRewriteURLsMixedCaseQuotesAndMetadata(t *testing.T) {
	cfg := benchConfig()
	html := `<HTML><BODY>` +
		`<A HREF='https://files.pythonhosted.org/packages/aa/demo-1.0-py3-none-any.whl#sha256=abc' DATA-REQUIRES-PYTHON='&gt;=3.8'>demo</A>` +
		`<a href="https://files.pythonhosted.org/packages/aa/demo-1.0.tar.gz">sdist</a>` +
		`<a href="">empty</a>` +
		`<a>no href</a>` +
		`</BODY></HTML>`
	out := string(RewriteURLs([]byte(html), "text/html; charset=utf-8", cfg))
	if !strings.Contains(out, `HREF='http://mirror.local:8080/packages/aa/demo-1.0-py3-none-any.whl#sha256=abc'`) {
		t.Fatalf("href not rewritten: %s", out)
	}
	if !strings.Contains(out, `data-dist-info-metadata="true"`) {
		t.Fatalf("metadata not injected: %s", out)
	}
	if !strings.Contains(out, `DATA-REQUIRES-PYTHON='>=3.8'`) {
		t.Fatalf("requires-python not unescaped: %s", out)
	}
	if !strings.Contains(out, `href="http://mirror.local:8080/packages/aa/demo-1.0.tar.gz"`) {
		t.Fatalf("sdist link not rewritten: %s", out)
	}
	if !strings.Contains(out, `href=""`) || !strings.Contains(out, `<a>no href</a>`) {
		t.Fatalf("unrelated content changed: %s", out)
	}
	// 不包含 <!DOCTYPE html> 的片段应补上完整 HTML5 头。
	if !strings.HasPrefix(strings.ToLower(out), "<!doctype html>") {
		t.Fatalf("missing html5 doctype: %s", out)
	}
}

func TestRewriteHrefAttrsSkipsMalformed(t *testing.T) {
	body := `<a href=>x</a><a href="unterminated`
	got := string(rewriteHrefAttrs([]byte(body), map[string]struct{}{"files.pythonhosted.org": {}}, "http://m", nil))
	if got != body {
		t.Fatalf("malformed input changed: %q", got)
	}
}
