package npm

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func benchCfg() config.Config {
	return config.Config{
		Server: config.ServerConfig{PublicHost: "mirror.local:8080"},
		Platforms: map[string]config.PlatformConfig{
			"npm": {
				Enabled:      true,
				Upstream:     "https://registry.npmjs.org",
				FileUpstream: "https://cdn.npmmirror.com",
			},
		},
	}
}

func buildPackument(n int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"name":"pkg","dist-tags":{"latest":"1.0.0"},"versions":{`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b,
			`"1.0.%d":{"name":"pkg","version":"1.0.%d","dist":{"tarball":"https://registry.npmjs.org/pkg/-/pkg-1.0.%d.tgz","integrity":"sha512-%s"},"dependencies":{"dep":"^1.0.0"},"peerDependencies":{"peer":"*"}}`,
			i, i, i, strings.Repeat("abc", 30))
	}
	b.WriteString(`}}`)
	return b.Bytes()
}

func BenchmarkRewritePackument500(b *testing.B) {
	body := buildPackument(500)
	cfg := benchCfg()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := RewritePackument(body, cfg)
		if len(out) == 0 {
			b.Fatal("empty rewrite")
		}
	}
}

func BenchmarkRewritePackumentPassthrough(b *testing.B) {
	body := bytes.Repeat([]byte("x"), 64<<10)
	cfg := benchCfg()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := RewritePackument(body, cfg); len(got) != len(body) {
			b.Fatal("passthrough modified")
		}
	}
}

func BenchmarkResolvePackumentTarball500(b *testing.B) {
	body := buildPackument(500)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, _, err := ResolvePackumentTarball(body, "^1.0.100"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParsePackageJSON(b *testing.B) {
	body := `{
	  "name": "app",
	  "version": "1.0.0",
	  "dependencies": {"a":"^1.0.0","b":"~2.1.0","c":"3.0.0","d":"latest","e":"file:../e"},
	  "devDependencies": {"jest":"^29.0.0","typescript":"^5.0.0"},
	  "optionalDependencies": {"f":"^1.0.0"},
	  "peerDependencies": {"g":">=1.0.0"}
	}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if refs, skipped := ParsePackageJSON(body); len(refs) == 0 {
			b.Fatalf("refs=%d skipped=%v", len(refs), skipped)
		}
	}
}

func BenchmarkParsePackageSpec(b *testing.B) {
	specs := []string{"lodash", "lodash@4.17.21", "@scope/pkg@^1.2.3", "pkg@npm:other@1.0.0", "not a spec"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = ParsePackageSpec(specs[i%len(specs)])
	}
}

func BenchmarkParseYarnLock(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&sb, "pkg-%d@^1.0.0:\n  version \"1.0.%d\"\n  resolved \"https://registry.yarnpkg.com/pkg-%d/-/pkg-%d-1.0.%d.tgz#abc\"\n  integrity sha512-%s\n\n",
			i, i, i, i, i, strings.Repeat("x", 80))
	}
	text := sb.String()
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if urls, _, ok := func() ([]string, []string, bool) {
			if !LookLikeYarnLock(text) {
				return nil, nil, false
			}
			u, s := ParseYarnLock(text)
			return u, s, true
		}(); !ok || len(urls) == 0 {
			b.Fatal("yarn lock parse failed")
		}
	}
}
