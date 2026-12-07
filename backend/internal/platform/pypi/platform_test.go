package pypi

import (
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestLookLikePrefetchText(t *testing.T) {
	p := &PyPIPlatform{}
	positives := map[string]string{
		"requirements": "requests==2.31.0\nflask>=2.0\nnumpy\n",
		"pep508":       "torch>=2.0; python_version >= '3.9'\n",
		"index ref":    "pip==24.0\n-r other.txt\n",
		"pyproject":    "[project]\nname = \"x\"\ndependencies = [\"requests>=2\"]\n",
		"poetry":       "[package]\nname = \"x\"\n\n[tool.poetry.dependencies]\npython = \"^3.11\"\nrequests = \"^2.31\"\n",
		"pipfile":      "[[source]]\nurl = \"https://pypi.org/simple\"\n\n[packages]\nrequests = \"*\"\n",
		"uv lock":      "version = 1\nrequires-python = \">=3.11\"\n\n[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\n",
	}
	for name, text := range positives {
		if !p.LookLikePrefetchText(text) {
			t.Errorf("%s: LookLikePrefetchText = false", name)
		}
	}

	negatives := map[string]string{
		"empty":            "",
		"comment only":     "# nothing\n\n",
		"npm package json": `{"name":"x","dependencies":{"react":"^18.0.0"}}`,
		"yarn lock":        "# yarn lockfile v1\n\nlodash@^4.17.21:\n  version \"4.17.21\"\n",
		"pnpm lock":        "lockfileVersion: 9.0\npackages:\n  lodash@4.17.21:\n    resolution: {integrity: sha512-x}\n",
		"docker compose":   "services:\n  web:\n    image: nginx:1.27\n",
		"pom":              "<project><groupId>a</groupId><artifactId>b</artifactId></project>",
		"go mod":           "module example.com/x\n\ngo 1.22\n\nrequire github.com/y/z v1.2.3\n",
		"gradle props":     "guava=com.google.guava:guava:33.0.0-jre\n",
		"image list":       "nginx:1.27\nredis:7\n",
	}
	for name, text := range negatives {
		if p.LookLikePrefetchText(text) {
			t.Errorf("%s: LookLikePrefetchText = true", name)
		}
	}
}

func TestRequirementLineHeuristics(t *testing.T) {
	positives := []string{
		"requests==2.31.0",
		"flask>=2.0,<3",
		"numpy",
		"torch[vision]~=2.0",
		"-r other.txt",
		"--requirement dev.txt",
	}
	for _, line := range positives {
		if !looksLikeRequirementLine(line) {
			t.Errorf("looksLikeRequirementLine(%q) = false", line)
		}
	}
	negatives := []string{
		"",
		"# comment",
		"--index-url https://pypi.org/simple",
		"nginx:1.27",
		"registry.example.com/app:1.0",
		"nginx@sha256:abc",
		"com.google.guava:guava:33.0.0",
		"rsc.io/quote@v1.5.2",
		"owner/repo",
		"datasets/owner/data@main",
		"https://huggingface.co/owner/repo",
	}
	for _, line := range negatives {
		if looksLikeRequirementLine(line) {
			t.Errorf("looksLikeRequirementLine(%q) = true", line)
		}
	}

	if !looksLikeDockerImageLine("nginx:1.27") || looksLikeDockerImageLine("requests==2.0") {
		t.Fatal("docker image heuristic wrong")
	}
	if !looksLikeGoModuleLine("rsc.io/quote@v1.5.2") || looksLikeGoModuleLine("lodash@4.17.21") {
		t.Fatal("go module heuristic wrong")
	}
	if !looksLikeHFRepoLine("owner/repo") || !looksLikeHFRepoLine("datasets/owner/data") {
		t.Fatal("hf repo heuristic wrong")
	}
	if looksLikeHFRepoLine("rsc.io/quote") || looksLikeHFRepoLine("requests==2") {
		t.Fatal("hf repo heuristic false positive")
	}
	if !looksLikeGradlePropertiesBlob("guava=com.google.guava:guava:33.0.0-jre\n") {
		t.Fatal("gradle props blob not recognised")
	}
	if looksLikeGradlePropertiesBlob("requests==2.0\n") {
		t.Fatal("requirements mistaken for gradle props")
	}
}

func TestParsePrefetchTextKinds(t *testing.T) {
	p := &PyPIPlatform{}
	cases := []struct {
		text string
		kind string
		ok   bool
	}{
		{"requests==2.31.0\nflask>=2.0\n", "pypi_req", true},
		{"[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\ndescription = \"x\"\npython-versions = \"^3.11\"\n\n[metadata]\nlock-version = \"2.0\"\n", "pypi_poetry_lock", true},
		{"version = 1\nrequires-python = \">=3.11\"\n\n[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\n", "pypi_uv_lock", true},
		{"[[source]]\nurl = \"https://pypi.org/simple\"\n\n[packages]\nrequests = \"*\"\n", "pypi_pipfile", true},
		{"[project]\nname = \"x\"\ndependencies = [\"requests>=2\"]\n", "pypi_pyproject", true},
		{"image list only", "", false},
	}
	for _, c := range cases {
		res, ok := p.ParsePrefetchText(c.text)
		if ok != c.ok || (ok && res.Kind != c.kind) {
			t.Errorf("ParsePrefetchText(%q) = kind=%q ok=%v, want %q %v", c.text, res.Kind, ok, c.kind, c.ok)
		}
	}
	if p.TextDetectPriority() != 0 {
		t.Fatalf("priority = %d", p.TextDetectPriority())
	}
}

func TestMergeWheelTags(t *testing.T) {
	pf := config.PrefetchConfig{
		TargetPython:   []string{"3.11", "3.9"},
		ExtraWheelTags: []string{"cp311-cp311-musllinux_1_2_x86_64", " CP311-CP311-MUSLLINUX_1_2_X86_64 ", ""},
	}
	tags := mergeWheelTags(pf)
	if len(tags) == 0 {
		t.Fatal("no tags")
	}
	seen := map[string]int{}
	for _, tag := range tags {
		if tag != strings.ToLower(tag) {
			t.Errorf("tag not lowercased: %q", tag)
		}
		seen[tag]++
		if seen[tag] > 1 {
			t.Errorf("duplicate tag %q", tag)
		}
	}
	if seen["cp311-cp311-musllinux_1_2_x86_64"] != 1 {
		t.Fatalf("extra tag missing: %v", tags)
	}
	// 未配置时退回默认 Python 目标版本
	if got := mergeWheelTags(config.PrefetchConfig{}); len(got) == 0 {
		t.Fatal("default tags empty")
	}
}

func TestPickMetadataURL(t *testing.T) {
	cases := []struct {
		files []string
		want  string
	}{
		{[]string{"https://f/pkg-1.0-py3-none-any.whl"}, "https://f/pkg-1.0-py3-none-any.whl.metadata"},
		{[]string{"https://f/pkg-1.0-py3-none-any.whl#sha256=abc"}, "https://f/pkg-1.0-py3-none-any.whl.metadata"},
		{[]string{"https://f/pkg-1.0-py3-none-any.whl?x=1"}, "https://f/pkg-1.0-py3-none-any.whl.metadata"},
		{[]string{"https://f/pkg-1.0-cp311-cp311-linux_x86_64.whl"}, "https://f/pkg-1.0-cp311-cp311-linux_x86_64.whl.metadata"},
		{[]string{"https://f/x.tar.gz", "https://f/pkg-1.0-none-any.whl"}, "https://f/pkg-1.0-none-any.whl.metadata"},
		{[]string{"https://f/pkg-1.0-py3-none-any.whl.metadata"}, "https://f/pkg-1.0-py3-none-any.whl.metadata"},
		{[]string{"https://f/x.tar.gz"}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := pickMetadataURL(c.files); got != c.want {
			t.Errorf("pickMetadataURL(%v) = %q, want %q", c.files, got, c.want)
		}
	}
}

func TestStripURLNoise(t *testing.T) {
	cases := map[string]string{
		"https://f/a.whl#sha256=abc": "https://f/a.whl",
		"https://f/a.whl?x=1":        "https://f/a.whl",
		"https://f/a.whl":            "https://f/a.whl",
		"#frag":                      "",
	}
	for in, want := range cases {
		if got := stripURLNoise(in); got != want {
			t.Errorf("stripURLNoise(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveMetadataUpstreamURL(t *testing.T) {
	cfg := config.PlatformConfig{
		FileUpstream:     "https://files.example/",
		MetadataUpstream: "https://meta.example",
	}
	cases := []struct {
		raw  string
		cfg  config.PlatformConfig
		want string
	}{
		{"https://files.pythonhosted.org/packages/ab/cd/pkg-1.0.whl", cfg, "https://meta.example/packages/ab/cd/pkg-1.0.whl.metadata"},
		{"https://files.pythonhosted.org/packages/ab/cd/pkg-1.0.whl.metadata", cfg, "https://meta.example/packages/ab/cd/pkg-1.0.whl.metadata"},
		{"https://files.pythonhosted.org/other/x.whl", cfg, "https://files.pythonhosted.org/other/x.whl"},
		{"https://files.pythonhosted.org/packages/x.whl", config.PlatformConfig{FileUpstream: "https://files.example"}, "https://files.example/packages/x.whl.metadata"},
		{"", cfg, ""},
		{"https://x/packages/a.whl", config.PlatformConfig{}, ""},
	}
	for _, c := range cases {
		if got := resolveMetadataUpstreamURL(c.raw, c.cfg); got != c.want {
			t.Errorf("resolveMetadataUpstreamURL(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}
