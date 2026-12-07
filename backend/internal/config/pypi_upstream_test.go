package config

import "testing"

func TestNormalizePlatformAcceptsPyPISimpleIndexURL(t *testing.T) {
	for _, upstream := range []string{
		"https://pypi.tuna.tsinghua.edu.cn",
		"https://pypi.tuna.tsinghua.edu.cn/simple",
		"https://pypi.tuna.tsinghua.edu.cn/simple/",
	} {
		got := NormalizePlatform("pypi", PlatformConfig{Upstream: upstream})
		const want = "https://pypi.tuna.tsinghua.edu.cn"
		if got.Upstream != want || got.FileUpstream != want {
			t.Fatalf("upstream %q normalized to index %q, files %q; want %q", upstream, got.Upstream, got.FileUpstream, want)
		}
	}

	got := NormalizePlatform("pypi", PlatformConfig{
		Upstream:     "https://mirrors.aliyun.com/pypi/simple/",
		FileUpstream: "https://files.example.com/pypi",
	})
	if got.Upstream != "https://mirrors.aliyun.com/pypi" || got.FileUpstream != "https://files.example.com/pypi" {
		t.Fatalf("path-prefixed mirror normalized to index %q, files %q", got.Upstream, got.FileUpstream)
	}
}
