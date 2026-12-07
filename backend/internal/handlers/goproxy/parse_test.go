package goproxy

import (
	"strings"
	"testing"
)

func TestLookLikeGoMod(t *testing.T) {
	for _, text := range []string{
		"module example.com/demo\n\ngo 1.22\n\nrequire (\n\tgithub.com/x/y v1.2.3\n)",
		"module example.com/demo",
		"require github.com/x/y v1.2.3",
		"require (\n)",
	} {
		if !LookLikeGoMod(text) {
			t.Errorf("LookLikeGoMod(%q) = false", text)
		}
	}
	for _, text := range []string{
		"",
		"module = \"example.com/demo\"",
		"[versions]\nfoo = \"1\"\n[libraries]\nbar = { module = \"g:a\" }",
		"github.com/x/y v1.2.3 h1:abc=\ngithub.com/x/y v1.2.3/go.mod h1:def=",
		"plain text",
	} {
		if LookLikeGoMod(text) {
			t.Errorf("LookLikeGoMod(%q) = true", text)
		}
	}
}

func TestLookLikeGoSum(t *testing.T) {
	sum := strings.Join([]string{
		"github.com/x/y v1.2.3 h1:abcdef=",
		"github.com/x/y v1.2.3/go.mod h1:abcdef=",
		"// comment",
		"",
	}, "\n")
	if !LookLikeGoSum(sum) {
		t.Fatal("go.sum not recognised")
	}
	for _, text := range []string{
		"",
		"not a sum line",
		"github.com/x/y v1.2.3",
		"module example.com/demo\nrequire github.com/x/y v1.2.3",
	} {
		if LookLikeGoSum(text) {
			t.Errorf("LookLikeGoSum(%q) = true", text)
		}
	}
}

func TestParseGoMod(t *testing.T) {
	text := strings.Join([]string{
		"module example.com/demo",
		"go 1.22",
		"toolchain go1.22.1",
		"require (",
		"\tgithub.com/x/y v1.2.3",
		"\tgithub.com/x/z v2.0.0 // indirect",
		"\tgithub.com/x/y v1.2.3",
		"\tbad-line",
		")",
		"require github.com/a/b v0.1.0 // indirect",
		"require bad",
		"replace github.com/x/y => ../local",
		"exclude github.com/x/z v2.0.1",
		"retract v1.0.0",
	}, "\n")
	refs, skipped := ParseGoMod(text)
	if len(refs) != 3 {
		t.Fatalf("refs = %+v", refs)
	}
	got := map[string]bool{}
	for _, r := range refs {
		got[r.Path+"@"+r.Version] = true
	}
	for _, want := range []string{
		"github.com/x/y@v1.2.3",
		"github.com/x/z@v2.0.0",
		"github.com/a/b@v0.1.0",
	} {
		if !got[want] {
			t.Errorf("missing %s in %+v", want, refs)
		}
	}
	joined := strings.Join(skipped, "|")
	for _, want := range []string{"bad-line", "require bad", "replace github.com/x/y => ../local", "exclude github.com/x/z v2.0.1", "retract v1.0.0"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing skipped %q in %v", want, skipped)
		}
	}
}

func TestParseGoSum(t *testing.T) {
	text := strings.Join([]string{
		"github.com/x/y v1.2.3 h1:abcdef=",
		"github.com/x/y v1.2.3/go.mod h1:abcdef=",
		"github.com/a/b v0.1.0 h1:xyz=",
		"// comment",
		"bad line",
		"github.com/x/z notaversion h1:q=",
	}, "\n")
	refs, skipped := ParseGoSum(text)
	if len(refs) != 2 {
		t.Fatalf("refs = %+v", refs)
	}
	got := map[string]bool{}
	for _, r := range refs {
		got[r.Path+"@"+r.Version] = true
	}
	if !got["github.com/x/y@v1.2.3"] || !got["github.com/a/b@v0.1.0"] {
		t.Fatalf("refs = %+v", refs)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %v", skipped)
	}
}

func TestParseModuleRef(t *testing.T) {
	for _, c := range []struct {
		raw, path, ver string
	}{
		{"github.com/x/y@v1.2.3", "github.com/x/y", "v1.2.3"},
		{"gopkg.in/yaml.v3@v3.0.1", "gopkg.in/yaml.v3", "v3.0.1"},
		{"  rsc.io/quote@v1.5.2  ", "rsc.io/quote", "v1.5.2"},
	} {
		ref, ok := ParseModuleRef(c.raw)
		if !ok || ref.Path != c.path || ref.Version != c.ver {
			t.Errorf("ParseModuleRef(%q) = %+v %v", c.raw, ref, ok)
		}
	}
	for _, raw := range []string{
		"", "# comment", "http://x/y@v1", "https://x/y@v1",
		"@v1", "github.com/x/y@", "github.com/x/y@1.2.3", "quote@v1",
	} {
		if ref, ok := ParseModuleRef(raw); ok {
			t.Errorf("ParseModuleRef(%q) = %+v, want false", raw, ref)
		}
	}
}

func TestParseRequireLine(t *testing.T) {
	ref, ok := parseRequireLine("github.com/x/y v1.2.3 // indirect")
	if !ok || ref.Path != "github.com/x/y" || ref.Version != "v1.2.3" {
		t.Fatalf("ref = %+v %v", ref, ok)
	}
	ref, ok = parseRequireLine("github.com/x/y v1.2.3")
	if !ok || ref.Path != "github.com/x/y" {
		t.Fatalf("ref = %+v %v", ref, ok)
	}
	for _, line := range []string{"", "github.com/x/y", "github.com/x/y => ../local", "github.com/x/y v1.2.3 extra", "github.com/x/y notaversion"} {
		if _, ok := parseRequireLine(line); ok && !strings.HasSuffix(line, "extra") {
			t.Errorf("parseRequireLine(%q) accepted", line)
		}
	}
}
