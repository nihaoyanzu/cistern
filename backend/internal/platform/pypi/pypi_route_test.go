package pypi

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestRouteWithSimpleIndexUpstream(t *testing.T) {
	for _, tc := range []struct{ input, index, file string }{
		{"https://pypi.tuna.tsinghua.edu.cn/simple/", "https://pypi.tuna.tsinghua.edu.cn/simple/pip/", "https://pypi.tuna.tsinghua.edu.cn/packages/ab/cd/pip-1.0.whl"},
		{"https://mirrors.aliyun.com/pypi/simple/", "https://mirrors.aliyun.com/pypi/simple/pip/", "https://mirrors.aliyun.com/pypi/packages/ab/cd/pip-1.0.whl"},
	} {
		cfg := config.NormalizePlatform("pypi", config.PlatformConfig{Upstream: tc.input})
		p := &PyPIPlatform{}
		index := p.Route("/simple/pip/", cfg)
		if index == nil || index.TargetURL != tc.index {
			t.Fatalf("input %q index route = %#v", tc.input, index)
		}
		file := p.Route("/packages/ab/cd/pip-1.0.whl", cfg)
		if file == nil || file.TargetURL != tc.file {
			t.Fatalf("input %q package route = %#v", tc.input, file)
		}
	}
}
