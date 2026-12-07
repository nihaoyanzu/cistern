package config

import "testing"

func TestDefaultPyPIUpstreamIsTsinghua(t *testing.T) {
	const index = "https://pypi.tuna.tsinghua.edu.cn/simple"
	const files = "https://pypi.tuna.tsinghua.edu.cn"
	for name, p := range map[string]PlatformConfig{
		"initial runtime":  defaultRuntime().Platforms["pypi"],
		"missing platform": defaultPlatformSeed("pypi"),
	} {
		if p.Upstream != index || p.FileUpstream != files {
			t.Fatalf("%s uses index %q, files %q; want %q and %q", name, p.Upstream, p.FileUpstream, index, files)
		}
	}
}

func TestNormalizePlatformAcceptsPyPISimpleIndexURL(t *testing.T) {
	for _, upstream := range []string{
		"https://pypi.tuna.tsinghua.edu.cn",
		"https://pypi.tuna.tsinghua.edu.cn/simple",
		"https://pypi.tuna.tsinghua.edu.cn/simple/",
	} {
		got := NormalizePlatform("pypi", PlatformConfig{Upstream: upstream})
		const index = "https://pypi.tuna.tsinghua.edu.cn/simple"
		const files = "https://pypi.tuna.tsinghua.edu.cn"
		if got.Upstream != index || got.FileUpstream != files {
			t.Fatalf("upstream %q normalized to index %q, files %q; want %q and %q", upstream, got.Upstream, got.FileUpstream, index, files)
		}
	}

	got := NormalizePlatform("pypi", PlatformConfig{
		Upstream:     "https://mirrors.aliyun.com/pypi/simple/",
		FileUpstream: "https://files.example.com/pypi",
	})
	if got.Upstream != "https://mirrors.aliyun.com/pypi/simple" || got.FileUpstream != "https://files.example.com/pypi" {
		t.Fatalf("path-prefixed mirror normalized to index %q, files %q", got.Upstream, got.FileUpstream)
	}

	got = NormalizePlatform("pypi", PlatformConfig{
		Upstream:     "https://mirrors.aliyun.com/pypi/simple/",
		FileUpstream: "https://mirrors.aliyun.com/pypi/simple/",
	})
	if got.Upstream != "https://mirrors.aliyun.com/pypi/simple" || got.FileUpstream != "https://mirrors.aliyun.com/pypi" {
		t.Fatalf("unified Aliyun URL normalized to index %q, files %q", got.Upstream, got.FileUpstream)
	}
}
