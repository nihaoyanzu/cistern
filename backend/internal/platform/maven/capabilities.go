package maven

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nihaoyanzu/cistern/internal/config"
	mavenhandler "github.com/nihaoyanzu/cistern/internal/handlers/maven"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

func (p *MavenPlatform) PackageCacheIdentity(_, _ string, _ http.Header, defaultKey string) (string, string) {
	return "maven:pkg:" + defaultKey, ""
}

func (p *MavenPlatform) DetectIndexContentType(upstreamCT, _ string, body []byte) string {
	return mavenhandler.DetectContentType("", upstreamCT, body)
}

// 上游没有独立摘要接口，但 Maven 仓库会在制品旁发布 .sha256 / .sha512 副文件。
// 首次回源时顺带拉一次（失败/不存在都按无摘要处理），后续命中直接复用 digests。

type mavenSeed struct {
	value string
	at    time.Time
}

var mavenSeeds sync.Map // url -> mavenSeed
var mavenInflight sync.Map // url -> chan struct{}
var mavenSeedCount int64
var mavenSeedMu sync.Mutex

const (
	mavenSeedTTL     = 30 * time.Minute
	maxMavenSeeds    = 20000
	mavenSeedMaxBody = 4 << 10
)

func seedCached(raw string) (string, bool) {
	v, ok := mavenSeeds.Load(raw)
	if !ok {
		return "", false
	}
	s := v.(mavenSeed)
	if time.Since(s.at) > mavenSeedTTL {
		mavenSeeds.Delete(raw)
		return "", false
	}
	return s.value, true
}

func seedStore(raw, value string) {
	mavenSeedMu.Lock()
	if _, loaded := mavenSeeds.LoadOrStore(raw, mavenSeed{value: value, at: time.Now()}); !loaded {
		mavenSeedCount++
	}
	over := mavenSeedCount > maxMavenSeeds
	mavenSeedMu.Unlock()
	if over {
		// 摘要只是加速器，超限直接清空
		mavenSeeds.Range(func(k, _ any) bool {
			mavenSeeds.Delete(k)
			return true
		})
		mavenSeedMu.Lock()
		mavenSeedCount = 0
		mavenSeedMu.Unlock()
	}
}

// SeedExpectedDigest 拉取制品的 .sha256 / .sha512 副文件，作为期望摘要。
// 返回空串表示上游没有可用摘要（例如只发布 .sha1 的旧制品）。
func (p *MavenPlatform) SeedExpectedDigest(ctx context.Context, targetURL string, cfg config.Config) string {
	u, err := url.Parse(targetURL)
	if err != nil || u.Path == "" {
		return ""
	}
	if !mavenhandler.IsPackagePath(u.Path) || mavenhandler.IsChecksumPath(u.Path) {
		return ""
	}
	if v, ok := seedCached(targetURL); ok {
		return v
	}
	// 同一制品的并发首请求只打一次上游
	if chAny, loaded := mavenInflight.LoadOrStore(targetURL, make(chan struct{})); loaded {
		select {
		case <-chAny.(chan struct{}):
		case <-ctx.Done():
			return ""
		}
		v, _ := seedCached(targetURL)
		return v
	}
	ch := make(chan struct{})
	defer func() {
		mavenInflight.Delete(targetURL)
		close(ch)
	}()
	client := platform.NewOutboundClient(cfg.Server.EffectiveUpstreamProxy(), 10*time.Second)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	val := fetchMavenChecksum(ctx, client, targetURL+".sha256", "sha256")
	if val == "" {
		val = fetchMavenChecksum(ctx, client, targetURL+".sha512", "sha512")
	}
	if val == "" {
		// Maven Central / 阿里云公共仓很多制品只发布 .sha1
		val = fetchMavenChecksum(ctx, client, targetURL+".sha1", "sha1")
	}
	seedStore(targetURL, val)
	return val
}

func fetchMavenChecksum(ctx context.Context, client *http.Client, rawURL, algo string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "cistern-mirror")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, mavenSeedMaxBody))
	if err != nil {
		return ""
	}
	want := 64
	switch algo {
	case "sha512":
		want = 128
	case "sha1":
		want = 40
	}
	hexSum := firstHexToken(string(body), want)
	if hexSum == "" {
		return ""
	}
	switch algo {
	case "sha256":
		return hexSum
	case "sha1":
		return "sha1:" + hexSum
	case "sha512":
		raw, err := hex.DecodeString(hexSum)
		if err != nil {
			return ""
		}
		return "sha512-" + base64.StdEncoding.EncodeToString(raw)
	}
	return ""
}

// firstHexToken 从 .sha256/.sha512 副文件里取出摘要（可能带文件名或前后空白）。
func firstHexToken(s string, want int) string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '*' || r == '/'
	})
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if len(f) != want {
			continue
		}
		ok := true
		for i := 0; i < len(f); i++ {
			c := f[i]
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
				ok = false
				break
			}
		}
		if ok {
			return strings.ToLower(f)
		}
	}
	return ""
}
