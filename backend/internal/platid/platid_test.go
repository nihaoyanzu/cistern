package platid

import "testing"

// 平台归属直接决定仪表盘分平台统计与 Maven SNAPSHOT TTL 之类的平台特化逻辑；
// 归错平台会让整类请求走错配置，因此这里按「键前缀」「URL 形状」两条路径分别钉住。
func TestOfByKeyPrefix(t *testing.T) {
	cases := []struct {
		key  string
		want string
	}{
		{"pypi:index:https://pypi.org/simple/", "pypi"},
		{"pypi:pkg:requests-2.31.0.tar.gz", "pypi"},
		{"huggingface:model:Qwen/Qwen2", "huggingface"},
		{"hf:pkg:abc", "huggingface"},
		{"goproxy:github.com/pkg/errors/@v/v0.9.1.zip", "goproxy"},
		{"docker:sha256:abc", "docker"},
		{"maven:org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar", "maven"},
		{"npm:react/-/react-18.2.0.tgz", "npm"},
		{"Pypi:Index:foo", "pypi"}, // 键前缀大小写不敏感
		{"unknown:key", "other"},
		{"", "other"},
	}
	for _, c := range cases {
		if got := Of(c.key, "", ""); got != c.want {
			t.Errorf("Of(key=%q) = %q, want %q", c.key, got, c.want)
		}
	}
}

func TestOfBySourceURL(t *testing.T) {
	cases := []struct {
		url  string
		kind string
		want string
	}{
		{"https://pypi.org/simple/requests/", "index", "pypi"},
		{"https://files.pythonhosted.org/packages/ab/cd/requests-2.31.0-py3-none-any.whl", "package", "pypi"},
		{"https://hf-mirror.com/Qwen/Qwen2-7B/resolve/main/model-00001-of-00002.safetensors", "package", "huggingface"},
		{"https://hf-mirror.com/api/models/Qwen/Qwen2-7B", "metadata", "huggingface"},
		{"https://proxy.golang.org/github.com/pkg/errors/@v/v0.9.1.zip", "package", "goproxy"},
		{"https://proxy.golang.org/sumdb/sum.golang.org/supported", "metadata", "goproxy"},
		{"https://registry-1.docker.io/v2/library/ubuntu/blobs/sha256:aaaa", "package", "docker"},
		{"https://repo1.maven.org/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar", "package", "maven"},
		{"https://repo1.maven.org/maven2/org/apache/commons/commons-lang3/maven-metadata.xml", "metadata", "maven"},
		{"https://registry.npmjs.org/react/-/react-18.2.0.tgz", "package", "npm"},
		{"https://registry.npmjs.org/react", "metadata", "npm"},
		{"https://registry.npmmirror.com/@types/node/-/node-20.0.0.tgz", "package", "npm"},
		{"https://example.com/static/app.js", "", "other"},
		{"https://mirrors.tuna.tsinghua.edu.cn/anaconda/pkgs/main/linux-64/repodata.json", "", "other"},
		{"", "package", "other"},
	}
	for _, c := range cases {
		if got := Of("", c.url, c.kind); got != c.want {
			t.Errorf("Of(url=%q kind=%q) = %q, want %q", c.url, c.kind, got, c.want)
		}
	}
}

// HuggingFace 的 /spaces/ 路径不属于可代理的模型制品，不能被归到 huggingface。
func TestBelongsRejectsHuggingFaceSpaces(t *testing.T) {
	if Belongs("huggingface", "", "https://huggingface.co/spaces/foo/bar", "package") {
		t.Fatal("spaces path classified as huggingface")
	}
}

// 单段路径容易误伤 PyPI 根 /simple/ 与 Docker /v2，必须显式排除。
func TestBelongsNPMDoesNotSwallowOtherRoots(t *testing.T) {
	for _, u := range []string{
		"https://pypi.org/simple",
		"https://registry-1.docker.io/v2",
		"https://repo1.maven.org/maven2",
		"https://example.com/sumdb",
	} {
		if Belongs("npm", "", u, "metadata") {
			t.Errorf("%q misclassified as npm", u)
		}
	}
}

func TestBelongsUnknownPlatform(t *testing.T) {
	if Belongs("conda", "conda:x", "https://example.com", "package") {
		t.Fatal("unknown platform should not match")
	}
}

// Order 里每个平台必须是 Belongs 认识的名称，否则排序会静默失效。
func TestOrderPlatformsAreKnown(t *testing.T) {
	for _, p := range Order {
		if p == "" {
			t.Fatal("empty platform in Order")
		}
		if !Belongs(p, p+":probe", "", "") {
			t.Errorf("Order entry %q is not recognized by Belongs", p)
		}
	}
}
