package huggingface

import (
	"reflect"
	"testing"
)

func TestParseRepoRef(t *testing.T) {
	cases := []struct {
		raw  string
		want RepoRef
		ok   bool
	}{
		{"owner/repo", RepoRef{"models", "owner/repo", "main"}, true},
		{" owner/repo ", RepoRef{"models", "owner/repo", "main"}, true},
		{"owner/repo@v2", RepoRef{"models", "owner/repo", "v2"}, true},
		{"owner/repo@refs/pr/1", RepoRef{"models", "owner/repo", "refs/pr/1"}, true},
		{"datasets/squad", RepoRef{"datasets", "squad", "main"}, true},
		{"datasets/owner/data", RepoRef{"datasets", "owner/data", "main"}, true},
		{"hf://owner/repo", RepoRef{"models", "owner/repo", "main"}, true},
		{"hf://datasets/owner/data", RepoRef{"datasets", "owner/data", "main"}, true},
		{"https://huggingface.co/owner/repo", RepoRef{"models", "owner/repo", "main"}, true},
		{"https://huggingface.co/owner/repo/resolve/main/a.bin", RepoRef{"models", "owner/repo", "main"}, true},
		{"https://huggingface.co/datasets/owner/data/raw/main/x.csv", RepoRef{"datasets", "owner/data", "main"}, true},
		{"https://huggingface.co/api/models/owner/repo", RepoRef{"models", "owner/repo", "main"}, true},
		{"https://huggingface.co/api/models/owner/repo/tree/v1", RepoRef{"models", "owner/repo", "v1"}, true},
		{"https://huggingface.co/api/datasets/owner/data/revision/dev", RepoRef{"datasets", "owner/data", "dev"}, true},
		// 干扰项
		{"", RepoRef{}, false},
		{"repo", RepoRef{}, false}, // 单段裸名留给 PyPI
		{"https://huggingface.co/", RepoRef{}, false},
		{"https://huggingface.co/api/", RepoRef{}, false},
		{"https://example.com/v2/library/x", RepoRef{}, false},
		{"v2/library/x", RepoRef{}, false},
		{"simple/pip", RepoRef{}, false},
		{"packages/foo", RepoRef{}, false},
		{"sumdb/x", RepoRef{}, false},
		{"owner/repo with space", RepoRef{}, false},
		{"owner/repo@sha256:abc", RepoRef{}, false},
		{"rsc.io/quote@v1.5.2", RepoRef{}, false},
		{"a/b/c", RepoRef{}, false}, // models 只允许 owner/repo
		{"datasets/a/b/c", RepoRef{}, false},
	}
	for _, c := range cases {
		got, ok := ParseRepoRef(c.raw)
		if ok != c.ok || got != c.want {
			t.Errorf("ParseRepoRef(%q) = %+v %v, want %+v %v", c.raw, got, ok, c.want, c.ok)
		}
	}
}

func TestSplitRepoFileSelector(t *testing.T) {
	cases := []struct {
		raw, id, sel string
		ok           bool
	}{
		{"owner/repo:config.json", "owner/repo", "config.json", true},
		{"owner/repo:dir/sub", "owner/repo", "dir/sub", true},
		{"owner/repo@dev:dir", "owner/repo", "dir", true},
		{"datasets/o/d", "o/d", "", true},
		{"https://huggingface.co/owner/repo", "owner/repo", "", true},
		{"owner/repo:", "owner/repo", "", false},
		{"owner/repo:/abs", "owner/repo", "", false},
		{"owner/repo:../etc", "owner/repo", "", false},
		{"owner/repo:a/../b", "owner/repo", "", false},
		{"repo", "repo", "", false},
	}
	for _, c := range cases {
		ref, sel, ok := SplitRepoFileSelector(c.raw)
		if ok != c.ok {
			t.Errorf("SplitRepoFileSelector(%q) ok = %v, want %v", c.raw, ok, c.ok)
			continue
		}
		if ok && (ref.ID != c.id || sel != c.sel) {
			t.Errorf("SplitRepoFileSelector(%q) = %+v %q, want id=%q sel=%q", c.raw, ref, sel, c.id, c.sel)
		}
	}
}

func TestMatchesFileSelector(t *testing.T) {
	cases := []struct {
		path, sel string
		want      bool
	}{
		{"a/b.bin", "", true},
		{"a/b.bin", "a/b.bin", true},
		{"a/b.bin", "a", true},
		{"a/b.bin", "a/", true},
		{"a/b.bin", "b.bin", true},
		{"a/b.bin", "B.BIN", true},
		{"a/b.bin", "c", false},
		{"a/b/c.bin", "b", false},
		{"abc/xyz.bin", "bc", false},
	}
	for _, c := range cases {
		if got := MatchesFileSelector(c.path, c.sel); got != c.want {
			t.Errorf("MatchesFileSelector(%q,%q) = %v, want %v", c.path, c.sel, got, c.want)
		}
	}
}

func TestTreeAndResolveURLs(t *testing.T) {
	if got := TreeAPIURL("https://hf/", "models", "o/r", ""); got != "https://hf/api/models/o/r/tree/main?recursive=true" {
		t.Fatalf("TreeAPIURL = %q", got)
	}
	if got := TreeAPIURL("https://hf", "datasets", "o/r", "dev"); got != "https://hf/api/datasets/o/r/tree/dev?recursive=true" {
		t.Fatalf("dataset TreeAPIURL = %q", got)
	}
	if got := TreeAPIURL("", "models", "o/r", "main"); got != "" {
		t.Fatalf("empty upstream = %q", got)
	}
	if got := ResolveFileURL("https://hf/", "models", "o/r", "main", "/a/b.bin"); got != "https://hf/o/r/resolve/main/a/b.bin" {
		t.Fatalf("ResolveFileURL = %q", got)
	}
	if got := ResolveFileURL("https://hf", "datasets", "o/d", "", "x.csv"); got != "https://hf/datasets/o/d/resolve/main/x.csv" {
		t.Fatalf("dataset ResolveFileURL = %q", got)
	}
	if got := ResolveFileURL("", "models", "o/r", "main", "a"); got != "" {
		t.Fatalf("empty upstream ResolveFileURL = %q", got)
	}
	// 非 models 的 repoType 按 models 处理
	if got := TreeAPIURL("https://hf", "weird", "o/r", "main"); got != "https://hf/api/models/o/r/tree/main?recursive=true" {
		t.Fatalf("weird repoType = %q", got)
	}
}

func TestParseTreeEntries(t *testing.T) {
	body := []byte(`[
	  {"type":"file","path":"a.bin","size":10,"oid":"abc"},
	  {"type":"directory","path":"dir","size":0},
	  {"type":"FILE","path":"b.bin","size":20},
	  {"type":"file","path":"","size":1}
	]`)
	entries, err := ParseTreeEntries(body)
	if err != nil || len(entries) != 4 {
		t.Fatalf("entries=%+v err=%v", entries, err)
	}
	paths := FilePathsFromTree(entries)
	if !reflect.DeepEqual(paths, []string{"a.bin", "b.bin"}) {
		t.Fatalf("paths = %v", paths)
	}
	if _, err := ParseTreeEntries([]byte("{}")); err == nil {
		t.Fatal("object accepted as tree array")
	}
	if _, err := ParseTreeEntries([]byte("bad")); err == nil {
		t.Fatal("bad JSON accepted")
	}
	if got := FilePathsFromTree(nil); len(got) != 0 {
		t.Fatalf("nil entries = %v", got)
	}
}

func TestParseRepoList(t *testing.T) {
	text := `# comment line
owner/repo
datasets/o/d@dev:data/train.csv
https://huggingface.co/other/repo
not a repo
owner/repo # trailing comment

`
	if !LookLikeHFRepoList(text) {
		t.Fatal("repo list not recognised")
	}
	items, skipped := ParseRepoList(text)
	want := []string{
		"owner/repo",
		"datasets/o/d@dev:data/train.csv",
		"other/repo",
		"owner/repo",
	}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("items = %v, want %v", items, want)
	}
	if len(skipped) != 1 {
		t.Fatalf("skipped = %v", skipped)
	}
	if LookLikeHFRepoList("") || LookLikeHFRepoList("not a repo\nnope") {
		t.Fatal("non-list recognised")
	}
	// 半数以上不是 repo 时不算列表
	if LookLikeHFRepoList("owner/repo\nbad\nbad\n") {
		t.Fatal("majority-invalid list recognised")
	}
}

func TestPathDetection(t *testing.T) {
	for _, p := range []string{
		"/api/models/o/r",
		"/api/datasets/o/d",
		"/api/resolve-cache/models/o/r/abc",
		"/api/models",
		"/o/r/resolve/main/a.bin",
		"/datasets/o/d/resolve/main/x.csv",
		"/o/r/raw/main/a.bin",
	} {
		if !IsHuggingFacePath(p) {
			t.Errorf("IsHuggingFacePath(%q) = false", p)
		}
	}
	for _, p := range []string{
		"/spaces/o/r",
		"/api/spaces/o/r",
		"/o/r",
		"/resolve/main/a.bin",
		"/simple/pip",
	} {
		if IsHuggingFacePath(p) {
			t.Errorf("IsHuggingFacePath(%q) = true", p)
		}
	}
	if !IsIndexPath("/api/models/o/r") || IsIndexPath("/o/r/resolve/main/x") {
		t.Fatal("IsIndexPath wrong")
	}
	if !IsHuggingFaceArtifactURL("https://huggingface.co/o/r/resolve/main/a.bin") {
		t.Fatal("artifact URL not recognised")
	}
	if IsHuggingFaceArtifactURL("https://example.com/") || IsHuggingFaceArtifactURL("::bad") {
		t.Fatal("foreign artifact URL accepted")
	}
}

func TestETagHelpers(t *testing.T) {
	cases := map[string]string{
		`"abc"`:      "abc",
		`W/"abc"`:    "abc",
		` W/ "abc" `: `"abc`, // 非标准弱校验前缀不剥
		"abc":        "abc",
		"":           "",
	}
	for in, want := range cases {
		if got := NormalizeETag(in); got != want {
			t.Errorf("NormalizeETag(%q) = %q, want %q", in, got, want)
		}
	}
	if got := BlobCacheKeyFromETag(`W/"x"`); got != "hf:blob:x" {
		t.Fatalf("BlobCacheKeyFromETag = %q", got)
	}
	if got := BlobCacheKeyFromETag(""); got != "" {
		t.Fatalf("empty etag = %q", got)
	}
}

func TestStripXetHeaders(t *testing.T) {
	h := map[string][]string{
		"X-Xet-Info": {"a"},
		"x-xet-hash": {"b"},
		"Link": {
			`<https://x/xet-auth>; rel="xet-auth"`,
			`<https://x/file>; rel="next"`,
			`<https://x/y>; rel="xet-meta"`,
		},
		"Content-Type": {"application/json"},
	}
	StripXetHeaders(h)
	if _, ok := h["X-Xet-Info"]; ok {
		t.Fatal("xet header not removed")
	}
	if _, ok := h["x-xet-hash"]; ok {
		t.Fatal("lowercase xet header not removed")
	}
	if got := h["Link"]; len(got) != 1 || got[0] != `<https://x/file>; rel="next"` {
		t.Fatalf("Link = %v", got)
	}
	if h["Content-Type"][0] != "application/json" {
		t.Fatal("unrelated header removed")
	}
	// 只有 xet 链接时整个 Link 删除
	h = map[string][]string{"Link": {`<a>; rel="xet-auth"`}}
	StripXetHeaders(h)
	if _, ok := h["Link"]; ok {
		t.Fatal("empty Link not removed")
	}
	StripXetHeaders(nil)
}

func TestDetectContentType(t *testing.T) {
	cases := []struct {
		path, upstream string
		body           []byte
		want           string
	}{
		{"/api/models/o/r", "application/json; charset=utf-8", nil, "application/json; charset=utf-8"},
		{"/api/models/o/r", "text/plain", nil, "text/plain"},
		{"/api/models/o/r", "", nil, "application/json"},
		{"/api/models/o/r", "application/octet-stream", nil, "application/json"},
		{"/o/r/resolve/main/a.json", "application/octet-stream", []byte(`{"a":1}`), "application/octet-stream"},
		{"/o/r/resolve/main/a.bin", "", []byte(`[1]`), "application/json"},
		{"/o/r/resolve/main/a.bin", "", []byte("plain"), "application/octet-stream"},
	}
	for _, c := range cases {
		if got := DetectContentType(c.path, c.upstream, c.body); got != c.want {
			t.Errorf("DetectContentType(%q,%q) = %q, want %q", c.path, c.upstream, got, c.want)
		}
	}
}
