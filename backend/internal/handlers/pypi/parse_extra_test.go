package pypi

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestParseRequiresDist(t *testing.T) {
	meta := strings.Join([]string{
		"Metadata-Version: 2.1",
		"Name: demo",
		"Requires-Dist: requests>=2.0",
		"Requires-Dist:   ",
		"summary: not a directive",
		"requires-dist: flask; python_version >= \"3.8\"",
	}, "\n")
	got := ParseRequiresDist([]byte(meta))
	if len(got) != 2 || got[0] != "requests>=2.0" || got[1] != `flask; python_version >= "3.8"` {
		t.Fatalf("requires = %v", got)
	}
	if out := ParseRequiresDist(nil); out != nil {
		t.Fatalf("empty metadata = %v", out)
	}
}

func TestSplitReqMarker(t *testing.T) {
	cases := []struct {
		raw, req, marker string
	}{
		{"requests>=2.0; python_version >= \"3.8\"", "requests>=2.0", `python_version >= "3.8"`},
		{"flask", "flask", ""},
		{"  a ;  b  ", "a", "b"},
	}
	for _, c := range cases {
		req, marker := SplitReqMarker(c.raw)
		if req != c.req || marker != c.marker {
			t.Errorf("SplitReqMarker(%q) = %q %q, want %q %q", c.raw, req, marker, c.req, c.marker)
		}
	}
}

func TestEvalMarker(t *testing.T) {
	linux := TargetEnv{Python: []string{"3.10"}, Platforms: []string{"linux"}}
	win := TargetEnv{Python: []string{"3.10"}, Platforms: []string{"win32"}}
	arm := TargetEnv{Python: []string{"3.11"}, Platforms: []string{"linux-arm"}}
	cases := []struct {
		marker string
		env    TargetEnv
		want   bool
	}{
		{"", linux, true},
		{`python_version >= "3.8"`, linux, true},
		{`python_version < "3.0"`, linux, false},
		{`python_full_version >= "3.10.0"`, linux, true},
		{`python_full_version < "3.10.0"`, linux, false},
		{`sys_platform == "linux"`, linux, true},
		{`sys_platform == "win32"`, linux, false},
		{`sys_platform == "win32"`, win, true},
		{`sys_platform != "win32"`, linux, true},
		{`platform_system == "Linux"`, linux, true},
		{`platform_system == "Windows"`, linux, false},
		{`platform_system == "Linux"`, arm, true},
		{`python_version >= "3.8" and sys_platform == "linux"`, linux, true},
		{`python_version >= "3.8" and sys_platform == "win32"`, linux, false},
		{`python_version >= "3.8" or sys_platform == "win32"`, linux, true},
		{`extra == "socks"`, linux, false},
		{`extra == ''`, linux, true},
		{`unknown_marker == "x"`, linux, true},
	}
	for _, c := range cases {
		if got := EvalMarker(c.marker, c.env); got != c.want {
			t.Errorf("EvalMarker(%q, %+v) = %v, want %v", c.marker, c.env, got, c.want)
		}
	}
	// 未配置平台时按默认目标平台（linux）评估。
	if !EvalMarker(`python_version >= "3.0"`, TargetEnv{Python: []string{"3.10"}}) {
		t.Fatal("default platform should match")
	}
}

func TestPythonVersionHelpers(t *testing.T) {
	vs := pythonVersionsFromFloor("3.9")
	if len(vs) != 5 || vs[0] != "3.9" || vs[len(vs)-1] != "3.13" {
		t.Fatalf("versions = %v", vs)
	}
	if got := pythonVersionsFromFloor("3.14"); len(got) != 1 || got[0] != "3.13" {
		t.Fatalf("clamped = %v", got)
	}
	if got := pythonVersionsFromFloor("x"); len(got) != 1 || got[0] != "x" {
		t.Fatalf("invalid = %v", got)
	}
	if got := pythonVersionsFromFloor(""); len(got) != 5 || got[0] != "3.9" {
		t.Fatalf("empty floor = %v", got)
	}
	if got := CPTagsFromFloor("3.9"); len(got) != 5 || got[0] != "cp39" || got[4] != "cp313" {
		t.Fatalf("cp tags = %v", got)
	}
	if got := CPTagsFromFloor("bad"); len(got) != 0 {
		t.Fatalf("bad cp tags = %v", got)
	}
	if got := CPTagsFromVersions([]string{"3.10", "3.10", "3.12", "bad"}); len(got) != 2 || got[0] != "cp310" || got[1] != "cp312" {
		t.Fatalf("cp tags from versions = %v", got)
	}
	if got := CPTagsFromVersions(nil); len(got) != 0 {
		t.Fatalf("nil cp tags = %v", got)
	}

	if cmpVersionStrings("3.10", ">=", "3.9") != true ||
		cmpVersionStrings("3.9", "<", "3.10") != true ||
		cmpVersionStrings("3.10", "==", "3.10.0") != true ||
		cmpVersionStrings("3.10", "!=", "3.10") != false ||
		cmpVersionStrings("3.10", ">", "3.10.1") != false ||
		cmpVersionStrings("3.10", "<=>", "1") != true {
		t.Fatal("cmpVersionStrings")
	}

	platforms := map[string]string{
		"win32": "win32", "win-arm": "win32", "darwin": "darwin", "darwin-arm": "darwin", "linux": "linux", "bogus": "linux",
	}
	for in, want := range platforms {
		if got := markerSysPlatform(in); got != want {
			t.Errorf("markerSysPlatform(%q) = %q, want %q", in, got, want)
		}
	}
	systems := map[string]string{
		"win32": "Windows", "win-arm": "Windows", "darwin": "Darwin", "darwin-arm": "Darwin", "linux": "Linux",
	}
	for in, want := range systems {
		if got := markerPlatformSystem(in); got != want {
			t.Errorf("markerPlatformSystem(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLockfileDetection(t *testing.T) {
	poetry := `[[package]]
name = "requests"
version = "2.31.0"
description = "HTTP library"
category = "main"

[metadata]
lock-version = "2.0"`

	uv := `version = 1
requires-python = ">=3.9"

[[package]]
name = "requests"
version = "2.31.0"
source = { registry = "https://pypi.org/simple" }
`

	if !LookLikePoetryLock(poetry) {
		t.Fatal("poetry lock not recognised")
	}
	if LookLikeUVLock(poetry) {
		t.Fatal("poetry lock also recognised as uv")
	}
	if !LookLikeUVLock(uv) {
		t.Fatal("uv lock not recognised")
	}
	if LookLikePoetryLock(uv) {
		t.Fatal("uv lock also recognised as poetry")
	}

	pyproject := `[project]
name = "demo"
dependencies = ["requests>=2.0"]
`
	if !LookLikePyProject(pyproject) {
		t.Fatal("pyproject not recognised")
	}
	if LookLikePyProject(poetry) || LookLikePyProject(uv) {
		t.Fatal("lockfile accepted as pyproject")
	}

	pipfile := `[[source]]
url = "https://pypi.org/simple"
verify_ssl = true

[packages]
requests = "*"
`
	if !LookLikePipfile(pipfile) {
		t.Fatal("pipfile not recognised")
	}
	if LookLikePipfile(poetry) || LookLikePipfile(uv) {
		t.Fatal("lockfile accepted as pipfile")
	}
	for _, s := range []string{"", "[packages]\nrequests = \"*\"\n[project]\nname = \"x\""} {
		if LookLikePipfile(s) {
			t.Errorf("LookLikePipfile(%q) = true", s)
		}
	}
}

func TestParsePoetryOrUVLock(t *testing.T) {
	text := `[[package]]
name = "requests"
version = "2.31.0"

[[package]]
name = "My_Pkg"
version = "1.0.0"

[[package]]
name = "no-version"

[[package]]
name = "3.11"
version = "1.0"

[[package]]
name = "requests"
version = "2.31.0"
`
	items, skipped := ParsePoetryOrUVLock(text)
	if len(items) != 2 || items[0] != "requests==2.31.0" || items[1] != "my-pkg==1.0.0" {
		t.Fatalf("items = %v", items)
	}
	joined := strings.Join(skipped, "|")
	for _, want := range []string{"no-version==", "3-11==1.0"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing skipped %q in %v", want, skipped)
		}
	}
	if got := splitTOMLTables("no tables", "[[package]]"); got != nil {
		t.Fatalf("splitTOMLTables = %v", got)
	}
}

func TestParsePipfile(t *testing.T) {
	text := `[[source]]
url = "https://pypi.org/simple"
verify_ssl = true

[packages]
requests = ">=2.0"
flask = {version = ">=2", extras = ["async"]}
pathdep = {path = "../x"}
gitdep = {git = "https://x/y"}
star = "*"
python = "3.11"
django = "==4.2.0"

[dev-packages]
pytest = "7.0"
not a line

[requires]
python_version = "3.11"
`
	items, skipped := ParsePipfile(text)
	want := map[string]bool{
		"requests>=2.0": true,
		"flask>=2":      true,
		"star":          true,
		"django==4.2.0": true,
		"pytest==7.0":   true,
	}
	if len(items) != len(want) {
		t.Fatalf("items = %v", items)
	}
	for _, it := range items {
		if !want[it] {
			t.Errorf("unexpected item %q", it)
		}
	}
	joined := strings.Join(skipped, "|")
	for _, want := range []string{"pathdep", "gitdep", `python = "3.11"`, "not a line"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing skipped %q in %v", want, skipped)
		}
	}

	pipCases := map[string]string{
		">=2.0": ">=2.0",
		"==1.0": "==1.0",
		"1.0":   "==1.0",
		"*":     "",
		`"1.0"`: "==1.0",
		"":      "",
	}
	for in, want := range pipCases {
		if got := normalizePipVersion(in); got != want {
			t.Errorf("normalizePipVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseDependencyTextRequirements(t *testing.T) {
	text := strings.Join([]string{
		"# top comment",
		"requests>=2.0  # inline",
		"flask==2.3.0 \\",
		"  --hash=sha256:abc",
		"-r other.txt",
		"-e git+https://github.com/x/y.git#egg=editable-pkg",
		"git+https://github.com/a/b.git#egg=vcs-pkg",
		"https://example.com/pkg.tar.gz",
		"requests>=2.0",
		"django",
		"bad!!spec",
	}, "\n")
	items, skipped := ParseDependencyText(text)
	want := map[string]bool{
		"requests>=2.0":                     true,
		"flask==2.3.0    --hash=sha256:abc": true,
		"editable-pkg":                      true,
		"vcs-pkg":                           true,
		"https://example.com/pkg.tar.gz":    true,
		"django":                            true,
	}
	if len(items) != len(want) {
		t.Fatalf("items = %v", items)
	}
	for _, it := range items {
		if !want[it] {
			t.Errorf("unexpected item %q", it)
		}
	}
	joined := strings.Join(skipped, "|")
	for _, want := range []string{"-r other.txt", "bad!!spec"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing skipped %q in %v", want, skipped)
		}
	}

	if items, skipped := ParseDependencyText("   "); items != nil || skipped != nil {
		t.Fatalf("empty text = %v %v", items, skipped)
	}
}

func TestParseDependencyTextTOML(t *testing.T) {
	text := `[project]
dependencies = [
  "requests>=2.0",
  "urllib3", # comment with apostrophe's
]

[project.optional-dependencies]
dev = ["pytest>=7"]

[dependency-groups]
test = ["coverage[toml]", "pytest-cov"]

[tool.poetry.dependencies]
python = "^3.10"
requests = "^2.31"
flask = { version = ">=2", extras = ["async"] }
local = { path = "../local" }
`
	items, skipped := ParseDependencyText(text)
	want := map[string]bool{
		"requests>=2.0":  true,
		"urllib3":        true,
		"pytest>=7":      true,
		"coverage[toml]": true,
		"pytest-cov":     true,
		"requests":       true,
		"flask>=2":       true,
	}
	if len(items) != len(want) {
		t.Fatalf("items = %v", items)
	}
	for _, it := range items {
		if !want[it] {
			t.Errorf("unexpected item %q", it)
		}
	}
	joined := strings.Join(skipped, "|")
	for _, want := range []string{"local"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing skipped %q in %v", want, skipped)
		}
	}
}

func TestPoetryVersionAndQuotedStrings(t *testing.T) {
	cases := map[string]string{
		"":      "name",
		"*":     "name",
		"^1.2":  "name",
		"~1.2":  "name",
		">=1.2": "name>=1.2",
		"==1.2": "name==1.2",
		"1.2.3": "name==1.2.3",
	}
	for in, want := range cases {
		if got := poetryVersionToSpec("name", in); got != want {
			t.Errorf("poetryVersionToSpec(%q) = %q, want %q", in, got, want)
		}
	}

	body := `"a", # don't
'b', "c`
	got := extractQuotedStrings(body)
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("quoted = %v", got)
	}

	if got := stripTOMLComment(`a = "x#y" # c`); got != `a = "x#y" ` {
		t.Fatalf("stripTOMLComment = %q", got)
	}

	idx, ok := scanTOMLBracket(`["a", ["b"], # ] comment
 "c"]`, 0)
	if !ok || idx <= 0 {
		t.Fatalf("scanTOMLBracket = %d %v", idx, ok)
	}
	if _, ok := scanTOMLBracket(`["unterminated`, 0); ok {
		t.Fatal("unterminated bracket accepted")
	}

	arrays := findNamedTOMLArrays(`dependencies = ["a", "b"]`, tomlDepsArrayRe)
	if len(arrays) != 1 || !strings.Contains(arrays[0], `"b"`) {
		t.Fatalf("named arrays = %v", arrays)
	}
	all := findAllTOMLArrays("[section]\nx = [\"a\"]\n")
	if len(all) != 1 || strings.TrimSpace(all[0]) != `"a"` {
		t.Fatalf("all arrays = %v", all)
	}
	if !isTOMLTableHeaderAt("[section]\n", 0) {
		t.Fatal("table header not detected")
	}
	if isTOMLTableHeaderAt(`x = ["a"]`, strings.Index(`x = ["a"]`, "[")) {
		t.Fatal("array mistaken for header")
	}
	sections := findTOMLSectionBodies("[a]\nx=1\n[b]\ny=2\n", optDepTableRe)
	if len(sections) != 0 {
		t.Fatalf("unexpected sections = %v", sections)
	}
}

func TestStripReqCommentAndVCS(t *testing.T) {
	cases := map[string]string{
		"requests  # comment":     "requests  ",
		"git+https://x/y#egg=pkg": "git+https://x/y#egg=pkg",
		`name == "a # b" # tail`:  `name == "a # b" `,
		"# whole":                 "",
	}
	for in, want := range cases {
		if got := stripReqComment(in); got != want {
			t.Errorf("stripReqComment(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"git+https://x", "hg+https://x", "svn+https://x", "bzr+https://x", "see git+https://x"} {
		if !isVCSReq(in) {
			t.Errorf("isVCSReq(%q) = false", in)
		}
	}
	if isVCSReq("requests") {
		t.Fatal("plain requirement is VCS")
	}
}

func TestRewriteURLs(t *testing.T) {
	cfg := config.Config{
		Server: config.ServerConfig{PublicHost: "mirror.local:8080"},
		Platforms: map[string]config.PlatformConfig{
			"pypi": {
				Upstream:         "https://pypi.tuna.tsinghua.edu.cn/simple",
				FileUpstream:     "https://mirror.example/pypi",
				MetadataUpstream: "https://mirror.example/pypi",
			},
		},
	}
	digest := strings.Repeat("a", 64)
	html := `<html><body>
<a href="https://files.pythonhosted.org/packages/aa/demo-1.0.0-py3-none-any.whl#sha256=` + digest + `" data-requires-python="&gt;=3.8">demo-1.0.0-py3-none-any.whl</a>
<a href="/pypi/packages/bb/other-2.0.0.tar.gz">other-2.0.0.tar.gz</a>
</body></html>`
	out := string(RewriteURLs([]byte(html), "text/html; charset=utf-8", cfg))
	if !strings.HasPrefix(out, "<!DOCTYPE html>") {
		t.Fatalf("missing doctype: %q", out)
	}
	if !strings.Contains(out, `href="http://mirror.local:8080/packages/aa/demo-1.0.0-py3-none-any.whl#sha256=`+digest+`"`) {
		t.Fatalf("absolute link not rewritten: %s", out)
	}
	if !strings.Contains(out, `data-dist-info-metadata="true"`) {
		t.Fatalf("metadata attribute missing: %s", out)
	}
	if !strings.Contains(out, `data-requires-python=">=3.8"`) {
		t.Fatalf("requires-python not unescaped: %s", out)
	}
	if !strings.Contains(out, `href="/packages/bb/other-2.0.0.tar.gz"`) {
		t.Fatalf("relative link not rewritten: %s", out)
	}

	// 已有 metadata 属性不重复注入
	html2 := `<a href="/packages/x.whl" data-core-metadata="true">x.whl</a>`
	out2 := string(RewriteURLs([]byte(html2), "text/html", cfg))
	if strings.Count(out2, "data-core-metadata") != 1 || strings.Contains(out2, "data-dist-info-metadata") {
		t.Fatalf("metadata duplicated: %s", out2)
	}

	// JSON simple
	jsonBody := `{"files":[{"url":"https://files.pythonhosted.org/packages/cc/x.whl#sha256=` + digest + `"}]}`
	out3 := RewriteURLs([]byte(jsonBody), "application/vnd.pypi.simple.v1+json", cfg)
	if !strings.Contains(string(out3), "http://mirror.local:8080/packages/cc/x.whl#sha256="+digest) {
		t.Fatalf("json link not rewritten: %s", out3)
	}
	if !strings.HasPrefix(string(out3), "{") {
		t.Fatalf("json should not get doctype: %s", out3)
	}

	// 非索引正文原样返回
	raw := []byte("binary")
	if got := RewriteURLs(raw, "application/octet-stream", cfg); !bytes.Equal(got, raw) {
		t.Fatal("non-index body modified")
	}
}

func TestHTMLSimpleToJSON(t *testing.T) {
	digest := strings.Repeat("b", 64)
	html := `<a href="../../packages/aa/demo-1.0.0.tar.gz#sha256=` + digest + `" data-requires-python="&gt;=3.8" data-yanked="bad">demo-1.0.0.tar.gz</a>
<a href="./other-2.0.0-py3-none-any.whl">other-<b>2.0.0</b>-py3-none-any.whl</a>
<a href="#fragment">skip</a>`
	out, err := HTMLSimpleToJSON([]byte(html), "https://mirror.example/simple/demo/")
	if err != nil {
		t.Fatalf("HTMLSimpleToJSON: %v", err)
	}
	var doc struct {
		Meta  map[string]any   `json:"meta"`
		Name  string           `json:"name"`
		Files []map[string]any `json:"files"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("json: %v", err)
	}
	if doc.Name != "demo" || doc.Meta["api-version"] != "1.0" {
		t.Fatalf("doc = %+v", doc)
	}
	if len(doc.Files) != 2 {
		t.Fatalf("files = %+v", doc.Files)
	}
	if doc.Files[0]["filename"] != "demo-1.0.0.tar.gz" || doc.Files[0]["requires-python"] != ">=3.8" || doc.Files[0]["yanked"] != true {
		t.Fatalf("file0 = %+v", doc.Files[0])
	}
	hashes, _ := doc.Files[0]["hashes"].(map[string]any)
	if hashes["sha256"] != digest {
		t.Fatalf("hashes = %+v", hashes)
	}
	if doc.Files[1]["filename"] != "other-2.0.0-py3-none-any.whl" {
		t.Fatalf("file1 = %+v", doc.Files[1])
	}
}

func TestExtractPackageNames(t *testing.T) {
	body := []byte(`<a href="requests/">requests</a>
<a href="/simple/flask/">flask</a>
<a href="https://mirror/simple/Django/">Django</a>
<a href="#x">x</a>
<a href="?q=1">q</a>
<a href="requests/">requests</a>
<a href="">empty</a>`)
	names := ExtractPackageNames(body)
	want := []string{"requests", "flask", "django"}
	if len(names) != len(want) {
		t.Fatalf("names = %v", names)
	}
	for i, w := range want {
		if names[i] != w {
			t.Errorf("names[%d] = %q, want %q", i, names[i], w)
		}
	}
}

func TestSelectFilesAndFilter(t *testing.T) {
	urls := []string{
		"https://files.example/demo-1.0.0.tar.gz",
		"https://files.example/demo-1.2.0.tar.gz",
		"https://files.example/demo-2.0.0.tar.gz",
		"https://files.example/demo-1.2.0-py3-none-any.whl",
	}
	req, err := ParseRequirement("demo<2.0")
	if err != nil {
		t.Fatal(err)
	}
	ver, matched, err := SelectFiles(urls, req)
	if err != nil || ver != "1.2.0" || len(matched) != 2 {
		t.Fatalf("SelectFiles = %q %v %v", ver, matched, err)
	}
	req, _ = ParseRequirement("demo")
	ver, matched, err = SelectFiles(urls, req)
	if err != nil || ver != "2.0.0" || len(matched) != 1 {
		t.Fatalf("SelectFiles no constraint = %q %v %v", ver, matched, err)
	}
	req, _ = ParseRequirement("demo>=3.0")
	if _, _, err := SelectFiles(urls, req); err == nil {
		t.Fatal("missing version succeeded")
	}
	if _, _, err := SelectFiles(urls, nil); err == nil {
		t.Fatal("nil requirement succeeded")
	}
	if _, _, err := SelectFiles([]string{"https://x/no-version.txt"}, req); err == nil {
		t.Fatal("no parseable files succeeded")
	}

	files := []string{
		"https://files.example/demo-1.0.0.tar.gz",
		"https://files.example/demo-1.0.0-py3-none-any.whl",
		"https://files.example/demo-1.0.0-cp310-cp310-manylinux_2_17_x86_64.whl",
		"https://files.example/demo-1.0.0-cp310-cp310-manylinux_2_17_aarch64.whl",
		"https://files.example/demo-1.0.0-cp310-cp310-win_amd64.whl",
		"https://files.example/demo-1.0.0-cp310-cp310-macosx_11_0_arm64.whl",
		"https://files.example/demo-1.0.0-cp310-cp310-manylinux_2_17_x86_64.whl",
	}
	got := FilterArtifacts(files, "portable", []string{"cp310"}, []string{"linux"})
	if len(got) != 3 {
		t.Fatalf("portable linux = %v", got)
	}
	if !strings.Contains(strings.Join(got, ","), "none-any") || !strings.Contains(strings.Join(got, ","), "x86_64") {
		t.Fatalf("portable linux = %v", got)
	}
	if len(FilterArtifacts(files, "portable", nil, []string{"linux"})) != 2 {
		t.Fatal("portable without tags should keep sdist+none-any")
	}
	if len(FilterArtifacts(files, "all", nil, []string{"linux"})) != 3 {
		t.Fatal("all without tags should keep platform x86_64")
	}
	win := FilterArtifacts(files, "all", nil, []string{"win32"})
	if len(win) != 3 || !strings.Contains(strings.Join(win, ","), "win_amd64") {
		t.Fatalf("win = %v", win)
	}
	arm := FilterArtifacts(files, "all", nil, []string{"linux-arm"})
	if len(arm) != 3 || !strings.Contains(strings.Join(arm, ","), "aarch64") {
		t.Fatalf("arm = %v", arm)
	}
}

func TestEnsureHTML5Document(t *testing.T) {
	if got := string(EnsureHTML5Document(nil)); !strings.HasPrefix(got, "<!DOCTYPE html>") {
		t.Fatalf("empty = %q", got)
	}
	if got := string(EnsureHTML5Document([]byte(`{"a":1}`))); got != `{"a":1}` {
		t.Fatalf("json = %q", got)
	}
	if got := string(EnsureHTML5Document([]byte("<html><body>x</body></html>"))); !strings.HasPrefix(got, "<!DOCTYPE html>") {
		t.Fatalf("html = %q", got)
	}
	if got := string(EnsureHTML5Document([]byte("plain"))); !strings.Contains(got, "plain") || !strings.HasPrefix(got, "<!DOCTYPE html>") {
		t.Fatalf("plain = %q", got)
	}
	if got := string(EnsureHTML5Document([]byte("\r\n<!DOCTYPE html>\n<html></html>"))); strings.HasPrefix(got, "\r\n") {
		t.Fatalf("doctype not trimmed = %q", got)
	}
	if got := string(EnsureHTML5Document([]byte("<!DOCTYPE html>\n<html></html>"))); got != "<!DOCTYPE html>\n<html></html>" {
		t.Fatalf("doctype body modified = %q", got)
	}
}

func TestIndexETagAndAccept(t *testing.T) {
	if IndexETag([]byte("a"), "http://x") != IndexETag([]byte("a"), "http://x") {
		t.Fatal("etag not stable")
	}
	if IndexETag([]byte("a"), "http://x") == IndexETag([]byte("a"), "http://y") {
		t.Fatal("etag ignores base")
	}
	cases := map[string]bool{
		"":                                    false,
		"*/*":                                 false,
		"application/vnd.pypi.simple.v1+json": true,
		"application/json":                    true,
		"application/json, text/html":         false,
		"text/html":                           false,
	}
	for accept, want := range cases {
		if got := PrefersJSONAccept(accept); got != want {
			t.Errorf("PrefersJSONAccept(%q) = %v, want %v", accept, got, want)
		}
	}
	if !IsHTMLContentType("text/html; charset=utf-8") || IsHTMLContentType("application/json") {
		t.Fatal("IsHTMLContentType")
	}
}

func TestIsPlausiblePackageName(t *testing.T) {
	for _, name := range []string{"requests", "My-Pkg", "zope.interface", "a"} {
		if !IsPlausiblePackageName(name) {
			t.Errorf("IsPlausiblePackageName(%q) = false", name)
		}
	}
	for _, name := range []string{"", "3.11", "linux", "win32", "darwin", "_hidden", "amd64"} {
		if IsPlausiblePackageName(name) {
			t.Errorf("IsPlausiblePackageName(%q) = true", name)
		}
	}
}
