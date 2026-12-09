package docker

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nihaoyanzu/cistern/internal/config"
	dockerhandler "github.com/nihaoyanzu/cistern/internal/handlers/docker"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

// DockerPlatform 实现 platform.Platform 及可选能力。
type DockerPlatform struct {
	authMu sync.Mutex
	src    *dockerhandler.TokenSource
	svc    string
	proxy  string
}

func (p *DockerPlatform) tokens(cfg config.Config) *dockerhandler.TokenSource {
	pcfg := cfg.Platforms["docker"]
	svc := dockerhandler.AuthServiceFromRegistry(pcfg.Upstream)
	proxy := cfg.Server.EffectiveUpstreamProxy()
	p.authMu.Lock()
	defer p.authMu.Unlock()
	if p.src != nil && p.svc == svc && p.proxy == proxy {
		return p.src
	}
	// 换票必须走与下载器一致的出站代理
	client := platform.NewOutboundClient(proxy, 30*time.Second)
	p.src = dockerhandler.NewTokenSource(svc, client)
	p.svc = svc
	p.proxy = proxy
	return p.src
}

func (p *DockerPlatform) TryLocalProbe(w http.ResponseWriter, r *http.Request, cfg config.Config) bool {
	if !dockerhandler.IsV2Root(r.URL.Path) {
		return false
	}
	pcfg, ok := cfg.Platforms["docker"]
	if !ok || !pcfg.Enabled {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "docker mirror is read-only", http.StatusMethodNotAllowed)
	}
	return true
}

func (p *DockerPlatform) InjectUpstreamAuth(ctx context.Context, headers http.Header, cfg config.Config, reqPath string) error {
	repo := ""
	if rp, _, ok := dockerhandler.ParseManifestPath(reqPath); ok {
		repo = rp
	} else if rp, _, ok := dockerhandler.ParseBlobPath(reqPath); ok {
		repo = rp
	} else {
		return nil
	}
	src := p.tokens(cfg)
	// 无 realm 时不预注入：先匿名试探，401 后再 ApplyChallenge（对齐 docker 客户端）
	if !src.HasRealm() {
		return nil
	}
	tok, err := src.Bearer(ctx, repo)
	if err != nil {
		return err
	}
	headers.Set("Authorization", "Bearer "+tok)
	return nil
}

func (p *DockerPlatform) InvalidateUpstreamAuth(cfg config.Config, reqPath string, challenge http.Header) {
	repo := ""
	if rp, _, ok := dockerhandler.ParseManifestPath(reqPath); ok {
		repo = rp
	} else if rp, _, ok := dockerhandler.ParseBlobPath(reqPath); ok {
		repo = rp
	}
	src := p.tokens(cfg)
	if ch, ok := dockerhandler.ParseBearerChallenge(challenge); ok {
		src.ApplyChallenge(ch) // 已清空缓存票
		return
	}
	if repo != "" {
		src.Invalidate(repo)
	}
}

func (p *DockerPlatform) IndexCacheVariant(accept string) string {
	return dockerhandler.ManifestAcceptVariant(accept)
}

func (p *DockerPlatform) PrepareIndexHeaders(_ string, headers http.Header) {
	if strings.TrimSpace(headers.Get("Accept")) == "" {
		headers.Set("Accept", dockerhandler.DefaultManifestAccept())
	}
}

func (p *DockerPlatform) DecorateIndexHeaders(w http.ResponseWriter, body []byte) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if len(body) == 0 {
		return
	}
	w.Header().Del("Docker-Content-Digest")
	sum := sha256.Sum256(body)
	w.Header().Set("Docker-Content-Digest", "sha256:"+hex.EncodeToString(sum[:]))
}

func (p *DockerPlatform) DecoratePackageHeaders(w http.ResponseWriter) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
}

func (p *DockerPlatform) PackageCacheIdentity(reqPath, _ string, _ http.Header, defaultKey string) (string, string) {
	if _, dig, ok := dockerhandler.ParseBlobPath(reqPath); ok {
		// 路径 digest 就是内容摘要（OCI 内容寻址）：sha256 直接用 hex，
		// sha512 转成 SRI；其它算法（或不认识的形式）不参与校验，避免拿错摘要把文件删掉。
		if hex := dockerSHA256Hex(dig); hex != "" {
			return dockerhandler.BlobCacheKey(dig), hex
		}
		if sri := dockerSHA512SRI(dig); sri != "" {
			return dockerhandler.BlobCacheKey(dig), sri
		}
		return dockerhandler.BlobCacheKey(dig), ""
	}
	return defaultKey, ""
}

// ExpectedIndexDigest 返回 manifest 应匹配的内容 sha256：
// 按 digest 拉取时以路径 digest 为准；按 tag 拉取时用上游 Docker-Content-Digest 头。
func (p *DockerPlatform) ExpectedIndexDigest(reqPath, _ string, respHeader http.Header) string {
	if _, dig, ok := dockerhandler.ParseManifestPath(reqPath); ok {
		if hex := dockerSHA256Hex(dig); hex != "" {
			return hex
		}
	}
	if respHeader != nil {
		if hex := dockerSHA256Hex(respHeader.Get("Docker-Content-Digest")); hex != "" {
			return hex
		}
	}
	return ""
}

// dockerSHA256Hex 只接受 sha256:<64 hex> 形式；其它算法（sha512 等）不参与校验。
func dockerSHA256Hex(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	v = strings.TrimPrefix(v, "sha256:")
	if len(v) != 64 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return v
}

// dockerSHA512SRI 把 sha512:<128 hex> 转成 SRI（sha512-<base64>）。
// 之前直接把 "sha512:..." 当 sha256 期望值传下去，命中/下载都会被判成哈希不符并删文件。
func dockerSHA512SRI(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	v = strings.TrimPrefix(v, "sha512:")
	if len(v) != 128 {
		return ""
	}
	raw, err := hex.DecodeString(v)
	if err != nil {
		return ""
	}
	return "sha512-" + base64.StdEncoding.EncodeToString(raw)
}

func (p *DockerPlatform) DetectIndexContentType(upstreamCT, _ string, body []byte) string {
	return dockerhandler.DetectManifestContentType(upstreamCT, body)
}
