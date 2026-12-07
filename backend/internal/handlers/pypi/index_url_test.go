package pypi

import (
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestSimpleIndexURLUsesConfiguredEndpoint(t *testing.T) {
	for _, tc := range []struct{ upstream, want string }{
		{"https://pypi.tuna.tsinghua.edu.cn/simple", "https://pypi.tuna.tsinghua.edu.cn/simple/pip/"},
		{"https://mirrors.aliyun.com/pypi/simple/", "https://mirrors.aliyun.com/pypi/simple/pip/"},
	} {
		if got := SimpleIndexURL(tc.upstream, "pip"); got != tc.want {
			t.Fatalf("SimpleIndexURL(%q) = %q, want %q", tc.upstream, got, tc.want)
		}
	}
}

func TestRewriteAliyunPackageLinkWithDirectIndexURL(t *testing.T) {
	cfg := config.Config{
		Server: config.ServerConfig{PublicHost: "http://localhost:18081"},
		Platforms: map[string]config.PlatformConfig{
			"pypi": {
				Upstream:     "https://mirrors.aliyun.com/pypi/simple",
				FileUpstream: "https://mirrors.aliyun.com/pypi",
			},
		},
	}
	got := string(RewriteURLs([]byte(`<a href="https://mirrors.aliyun.com/pypi/packages/ab/cd/pip-1.0.whl#sha256=abc">pip</a>`), "text/html", cfg))
	if !strings.Contains(got, `href="http://localhost:18081/packages/ab/cd/pip-1.0.whl#sha256=abc"`) {
		t.Fatalf("rewritten link = %q", got)
	}
}
