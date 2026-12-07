package pypi

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestRouteWithSimpleIndexUpstream(t *testing.T) {
	cfg := config.NormalizePlatform("pypi", config.PlatformConfig{
		Upstream: "https://pypi.tuna.tsinghua.edu.cn/simple/",
	})
	p := &PyPIPlatform{}
	index := p.Route("/simple/pip/", cfg)
	if index == nil || index.TargetURL != "https://pypi.tuna.tsinghua.edu.cn/simple/pip/" {
		t.Fatalf("index route = %#v", index)
	}
	file := p.Route("/packages/ab/cd/pip-1.0.whl", cfg)
	if file == nil || file.TargetURL != "https://pypi.tuna.tsinghua.edu.cn/packages/ab/cd/pip-1.0.whl" {
		t.Fatalf("package route = %#v", file)
	}
}
