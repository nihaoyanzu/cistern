package pypi

import (
	"testing"
)

func TestParseRequirement(t *testing.T) {
	cases := []struct {
		raw     string
		name    string
		cons    [][2]string
		wantErr bool
	}{
		{"requests", "requests", nil, false},
		{" requests ", "requests", nil, false},
		{"requests==2.31.0", "requests", [][2]string{{"==", "2.31.0"}}, false},
		{"requests===2.31.0", "requests", [][2]string{{"===", "2.31.0"}}, false},
		{"requests>=2.0,<3", "requests", [][2]string{{">=", "2.0"}, {"<", "3"}}, false},
		{"requests >= 2.0 , < 3", "requests", [][2]string{{">=", "2.0"}, {"<", "3"}}, false},
		{"requests[security]>=2.0", "requests", [][2]string{{">=", "2.0"}}, false},
		{"requests>=2.0; python_version<'3.9'", "requests", [][2]string{{">=", "2.0"}}, false},
		{"numpy~=1.26", "numpy", [][2]string{{"~=", "1.26"}}, false},
		{"pkg!=1.0", "pkg", [][2]string{{"!=", "1.0"}}, false},
		{"zope.interface", "zope.interface", nil, false},
	}
	for _, c := range cases {
		req, err := ParseRequirement(c.raw)
		if (err != nil) != c.wantErr {
			t.Errorf("ParseRequirement(%q) err = %v", c.raw, err)
			continue
		}
		if err != nil {
			continue
		}
		if req.Name != c.name {
			t.Errorf("ParseRequirement(%q) name = %q, want %q", c.raw, req.Name, c.name)
		}
		if len(req.Constraints) != len(c.cons) {
			t.Errorf("ParseRequirement(%q) constraints = %+v", c.raw, req.Constraints)
			continue
		}
		for i, want := range c.cons {
			if req.Constraints[i].Op != want[0] || req.Constraints[i].Version != want[1] {
				t.Errorf("ParseRequirement(%q) constraint[%d] = %+v, want %v", c.raw, i, req.Constraints[i], want)
			}
		}
	}

	for _, bad := range []string{"", "  ", "-bad", "pkg[unclosed", "pkg^1.0"} {
		if _, err := ParseRequirement(bad); err == nil {
			t.Errorf("ParseRequirement(%q) should fail", bad)
		}
	}
}

func TestNormalizeName(t *testing.T) {
	cases := map[string]string{
		"Requests":          "requests",
		"zope.interface":    "zope-interface",
		"my_pkg":            "my-pkg",
		"a--b__c..d":        "a-b-c-d",
		"  Foo_Bar  ":       "foo-bar",
		"already-normal":    "already-normal",
		"":                  "",
		"UPPER.CASE_Name-1": "upper-case-name-1",
	}
	for in, want := range cases {
		if got := NormalizeName(in); got != want {
			t.Errorf("NormalizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in        string
		epoch     int
		release   []int
		preKind   int
		preNum    int
		post, dev int
		wantErr   bool
	}{
		{"1.2.3", 0, []int{1, 2, 3}, 0, 0, -1, -1, false},
		{"1", 0, []int{1}, 0, 0, -1, -1, false},
		{"1.0.0.0", 0, []int{1, 0, 0, 0}, 0, 0, -1, -1, false},
		{"1!2.0", 1, []int{2, 0}, 0, 0, -1, -1, false},
		{"2.0+local.1", 0, []int{2, 0}, 0, 0, -1, -1, false},
		{"1.0a1", 0, []int{1, 0}, 1, 1, -1, -1, false},
		{"1.0b3", 0, []int{1, 0}, 2, 3, -1, -1, false},
		{"1.0rc1", 0, []int{1, 0}, 3, 1, -1, -1, false},
		{"1.0pre2", 0, []int{1, 0}, 3, 2, -1, -1, false},
		{"1.0.post1", 0, []int{1, 0}, 0, 0, 1, -1, false},
		{"1.0post1", 0, []int{1, 0}, 0, 0, 1, -1, false},
		{"1.0rev2", 0, []int{1, 0}, 0, 0, 2, -1, false},
		{"1.0.dev3", 0, []int{1, 0}, 0, 0, -1, 3, false},
		{"1.0a1.dev2", 0, []int{1, 0}, 1, 1, -1, 2, false},
		{"1.0rc1.post2.dev3", 0, []int{1, 0}, 3, 1, 2, 3, false},
		{"  1.2.3  ", 0, []int{1, 2, 3}, 0, 0, -1, -1, false},
		{"1.0-beta", 0, []int{1, 0}, 2, 0, -1, -1, false},
	}
	for _, c := range cases {
		v, err := ParseVersion(c.in)
		if (err != nil) != c.wantErr {
			t.Errorf("ParseVersion(%q) err = %v", c.in, err)
			continue
		}
		if err != nil {
			continue
		}
		if v.Epoch != c.epoch {
			t.Errorf("%q epoch = %d, want %d", c.in, v.Epoch, c.epoch)
		}
		if len(v.Release) != len(c.release) {
			t.Errorf("%q release = %v, want %v", c.in, v.Release, c.release)
			continue
		}
		for i := range c.release {
			if v.Release[i] != c.release[i] {
				t.Errorf("%q release = %v, want %v", c.in, v.Release, c.release)
				break
			}
		}
		if v.PreKind != c.preKind || v.PreNum != c.preNum || v.Post != c.post || v.Dev != c.dev {
			t.Errorf("%q pre/post/dev = %d.%d.%d.%d, want %d.%d.%d.%d",
				c.in, v.PreKind, v.PreNum, v.Post, v.Dev, c.preKind, c.preNum, c.post, c.dev)
		}
	}

	for _, bad := range []string{"", "   ", "abc", "1..2", "!1.0"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("ParseVersion(%q) should fail", bad)
		}
	}
}

// PEP 440 排序：dev < pre < release < post，release 段按数值/补零比较。
func TestCompareVersions(t *testing.T) {
	ordered := []string{
		"1.0.dev1",
		"1.0a1",
		"1.0a2",
		"1.0b1",
		"1.0rc1",
		"1.0",
		"1.0.post1",
		"1.0.1",
		"1.1",
		"2.0",
		"1!0.1",
	}
	for i := 0; i < len(ordered)-1; i++ {
		a, err := ParseVersion(ordered[i])
		if err != nil {
			t.Fatal(err)
		}
		b, err := ParseVersion(ordered[i+1])
		if err != nil {
			t.Fatal(err)
		}
		if got := Compare(a, b); got >= 0 {
			t.Fatalf("Compare(%q, %q) = %d, want < 0", ordered[i], ordered[i+1], got)
		}
		if got := Compare(b, a); got <= 0 {
			t.Fatalf("Compare(%q, %q) = %d, want > 0", ordered[i+1], ordered[i], got)
		}
	}

	// 1.0 == 1.0.0（补零）
	a, _ := ParseVersion("1.0")
	b, _ := ParseVersion("1.0.0")
	if Compare(a, b) != 0 {
		t.Fatalf("1.0 should equal 1.0.0")
	}
	if !equalPublic(a, b) {
		t.Fatal("equalPublic(1.0, 1.0.0) = false")
	}
	// 不同 pre 号/本地版本不相等
	if equalPublic(a, mustVersion(t, "1.0+local")) != true {
		t.Fatal("local version should not affect public equality")
	}
}

func mustVersion(t *testing.T, s string) Version {
	t.Helper()
	v, err := ParseVersion(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSatisfy(t *testing.T) {
	cases := []struct {
		version string
		spec    string
		want    bool
	}{
		{"2.31.0", "requests", true},
		{"2.31.0", "requests==2.31.0", true},
		{"2.31.0", "requests==2.31", true}, // == 按补零比较
		{"2.31.1", "requests==2.31.0", false},
		{"2.31.0", "projects===2.31.0", true},
		{"2.31.0", "projects===2.31", false}, // === 精确字符串
		{"2.31.0", "requests!=2.31.0", false},
		{"2.30.0", "requests!=2.31.0", true},
		{"2.31.0", "requests>=2.0", true},
		{"1.9.0", "requests>=2.0", false},
		{"1.9.0", "requests<2.0", true},
		{"2.0", "requests<=2.0", true},
		{"2.0.1", "requests<=2.0", false},
		{"2.31.5", "requests~=2.31.0", true},
		{"2.32.0", "requests~=2.31.0", false},
		{"2.31.0", "requests>=2.0,<3", true},
		{"3.1.0", "requests>=2.0,<3", false},
		{"1.5.0", "requests>=2.0,<3", false},
	}
	for _, c := range cases {
		req, err := ParseRequirement(c.spec)
		if err != nil {
			t.Fatalf("parse %q: %v", c.spec, err)
		}
		v := mustVersion(t, c.version)
		got, err := Satisfy(v, req.Constraints)
		if err != nil {
			t.Fatalf("satisfy %q %q: %v", c.version, c.spec, err)
		}
		if got != c.want {
			t.Errorf("Satisfy(%q, %q) = %v, want %v", c.version, c.spec, got, c.want)
		}
	}

	// 无约束 → 全部满足
	if ok, err := Satisfy(mustVersion(t, "0.0.1"), nil); !ok || err != nil {
		t.Fatal("empty constraints should match")
	}
	// 非法约束版本
	if _, err := Satisfy(mustVersion(t, "1.0"), []Constraint{{Op: ">=", Version: "abc"}}); err == nil {
		t.Fatal("invalid constraint version accepted")
	}
	// 未知运算符
	if _, err := Satisfy(mustVersion(t, "1.0"), []Constraint{{Op: "^", Version: "1.0"}}); err == nil {
		t.Fatal("unknown operator accepted")
	}
}

func TestParseArtifactFilename(t *testing.T) {
	cases := []struct {
		in, name, version, typ string
	}{
		{"requests-2.31.0-py3-none-any.whl", "requests", "2.31.0", "wheel"},
		{"PyYAML-6.0.1-cp311-cp311-manylinux_2_17_x86_64.manylinux2014_x86_64.whl", "pyyaml", "6.0.1", "wheel"},
		{"zope.interface-6.0-py3-none-any.whl", "zope-interface", "6.0", "wheel"},
		{"requests-2.31.0.tar.gz", "requests", "2.31.0", "sdist"},
		{"requests-2.31.0.zip", "requests", "2.31.0", "sdist"},
		{"pkg-1.0-py3-none-any.whl.metadata", "pkg", "1.0", "metadata"},
		{"pkg-1.0.tar.gz.metadata", "pkg", "1.0", "metadata"},
		{"weird.txt", "", "", "other"},
		{"", "", "", "other"},
		{"simple/index.html", "", "", "other"},
	}
	for _, c := range cases {
		got := ParseArtifactFilename(c.in)
		if got.Name != c.name || got.Version != c.version || got.Type != c.typ {
			t.Errorf("ParseArtifactFilename(%q) = %+v, want name=%q version=%q type=%q", c.in, got, c.name, c.version, c.typ)
		}
	}
}

func TestParseArtifactURL(t *testing.T) {
	cases := []struct {
		url, kind, name, typ string
	}{
		{"https://pypi.org/simple/requests/", "index", "requests", "index"},
		{"https://pypi.org/simple/Foo_Bar/", "", "foo-bar", "index"},
		{"https://files.pythonhosted.org/packages/ab/cd/requests-2.31.0-py3-none-any.whl", "package", "requests", "wheel"},
		// 旧布局 /packages/.../<name>/file：文件名解析不出时用目录名兜底
		{"https://mirror.test/packages/ab/cd/zope.interface/x.unknown", "package", "zope-interface", "other"},
		// 新内容寻址布局：倒数第二段是哈希，不能当包名
		{"https://mirror.test/packages/ab/cd/0123456789abcdef0123456789abcdef/x.unknown", "package", "", "other"},
	}
	for _, c := range cases {
		got := ParseArtifactURL(c.url, c.kind)
		if got.Name != c.name || got.Type != c.typ {
			t.Errorf("ParseArtifactURL(%q) = %+v, want name=%q type=%q", c.url, got, c.name, c.typ)
		}
	}
}

func TestIsPackageArtifactPath(t *testing.T) {
	for _, p := range []string{
		"/packages/ab/cd/pkg.whl",
		"/packages/ab/cd/pkg.tar.gz",
		"/packages/x/pkg.tar.bz2",
		"/packages/x/pkg.tar.xz",
		"/packages/x/pkg.egg",
		"/packages/x/pkg.zip",
		"/packages/x/pkg.exe",
		"/packages/x/pkg.whl.metadata",
	} {
		if !IsPackageArtifactPath(p) {
			t.Errorf("IsPackageArtifactPath(%q) = false", p)
		}
	}
	for _, p := range []string{
		"", "/packages", "/packages/", "/packages/index.html", "/packages/ab/cd/", "/simple/requests/",
	} {
		if IsPackageArtifactPath(p) {
			t.Errorf("IsPackageArtifactPath(%q) = true", p)
		}
	}
}

func TestParseLinkDigest(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	algo, digest, clean := ParseLinkDigest("https://x/pkg.whl#sha256=" + sha)
	if algo != "sha256" || digest != sha || clean != "https://x/pkg.whl" {
		t.Fatalf("sha256 fragment: %q %q %q", algo, digest, clean)
	}
	// 多算法 fragment 里挑 sha256
	algo, digest, clean = ParseLinkDigest("https://x/pkg.whl#md5=abc,sha256=" + sha)
	if algo != "sha256" || digest != sha {
		t.Fatalf("mixed fragment: %q %q %q", algo, digest, clean)
	}
	// sha256 长度不对 → 丢弃，但 cleanURL 仍应去掉 fragment
	algo, digest, clean = ParseLinkDigest("https://x/pkg.whl#sha256=short")
	if algo != "" || digest != "" || clean != "https://x/pkg.whl" {
		t.Fatalf("short digest: %q %q %q", algo, digest, clean)
	}
	// 非 sha256 算法
	algo, digest, clean = ParseLinkDigest("https://x/pkg.whl#md5=abc")
	if algo != "" || digest != "" || clean != "https://x/pkg.whl" {
		t.Fatalf("md5 fragment: %q %q %q", algo, digest, clean)
	}
	if _, _, clean := ParseLinkDigest("https://x/pkg.whl"); clean != "https://x/pkg.whl" {
		t.Fatalf("no fragment: %q", clean)
	}
}

func TestExtractArtifactRefs(t *testing.T) {
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	jsonBody := []byte(`{"files":[
		{"url":"/pkg/a.whl","hashes":{"sha256":"` + sha + `"}},
		{"url":"/pkg/b.whl","hashes":{},"yanked":true},
		{"url":"/pkg/c.whl","hashes":{},"yanked":false},
		{"url":""}
	]}`)
	refs := ExtractArtifactRefs(jsonBody, "https://mirror.test/simple/pkg/")
	if len(refs) != 3 {
		t.Fatalf("refs = %d, want 3", len(refs))
	}
	if refs[0].URL != "https://mirror.test/pkg/a.whl" || refs[0].SHA256 != sha {
		t.Fatalf("ref0 = %+v", refs[0])
	}
	if !refs[1].Yanked || refs[2].Yanked {
		t.Fatalf("yanked flags = %v/%v", refs[1].Yanked, refs[2].Yanked)
	}

	html := []byte(`<html><body>
		<a href="/packages/ab/cd/a.whl#sha256=` + sha + `">a</a>
		<a href="https://files.example.com/b.tar.gz">b</a>
		<a>not a link</a>
	</body></html>`)
	refs = ExtractArtifactRefs(html, "https://mirror.test/simple/pkg/")
	if len(refs) != 2 {
		t.Fatalf("html refs = %d, want 2", len(refs))
	}
	if refs[0].URL != "https://mirror.test/packages/ab/cd/a.whl" || refs[0].SHA256 != sha {
		t.Fatalf("html ref0 = %+v", refs[0])
	}
	if refs[1].URL != "https://files.example.com/b.tar.gz" {
		t.Fatalf("html ref1 = %+v", refs[1])
	}

	if got := ExtractArtifactRefs(nil, "https://x/"); len(got) != 0 {
		t.Fatalf("empty body refs = %+v", got)
	}
}

func TestSimpleIndexURL(t *testing.T) {
	if got := SimpleIndexURL("https://pypi.org/simple/", "Foo_Bar"); got != "https://pypi.org/simple/foo-bar/" {
		t.Fatalf("SimpleIndexURL = %q", got)
	}
	if got := SimpleIndexURL("https://pypi.org/simple", "requests"); got != "https://pypi.org/simple/requests/" {
		t.Fatalf("SimpleIndexURL = %q", got)
	}
}
