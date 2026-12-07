package proxy

import (
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"testing"
)

func TestIndexDigestFollowsConfiguredFileUpstream(t *testing.T) {
	const digest = "5b20f753242bdf7cb0dcd9be91c903e442163817f0c3a2049178ad90252407c2"
	const path = "/packages/43/70/7105ed855b1ca7df873387e90ce81e1761fa7ff7bb0f6ca939903392d552/unsloth_zoo-2026.12.2-py3-none-any.whl"
	body := []byte(`<a href="https://files.pythonhosted.org` + path + `#sha256=` + digest + `">wheel</a>`)
	cfg := config.Config{Platforms: map[string]config.PlatformConfig{"pypi": {FileUpstream: "https://mirrors.aliyun.com/pypi"}}}
	rememberIndexDigests(body, "https://mirrors.aliyun.com/pypi/simple/unsloth-zoo/", cfg)
	if got := downloader.LookupDigest("https://mirrors.aliyun.com/pypi" + path); got != digest {
		t.Fatalf("mirror digest = %q, want %q", got, digest)
	}
}

func TestJSONIndexDigestFollowsConfiguredFileUpstream(t *testing.T) {
	const digest = "5b20f753242bdf7cb0dcd9be91c903e442163817f0c3a2049178ad90252407c2"
	const path = "/packages/43/70/7105ed855b1ca7df873387e90ce81e1761fa7ff7bb0f6ca939903392d552/unsloth_zoo-2026.12.2-py3-none-any.whl"
	body := []byte(`{"files":[{"url":"https://files.pythonhosted.org` + path + `","hashes":{"sha256":"` + digest + `"}}]}`)
	cfg := config.Config{Platforms: map[string]config.PlatformConfig{"pypi": {FileUpstream: "https://mirrors.aliyun.com/pypi"}}}
	rememberIndexDigests(body, "https://mirrors.aliyun.com/pypi/simple/unsloth-zoo/", cfg)
	if got := downloader.LookupDigest("https://mirrors.aliyun.com/pypi" + path); got != digest {
		t.Fatalf("mirror digest = %q, want %q", got, digest)
	}
}
