package huggingface

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/cache"
	hfhandler "github.com/nihaoyanzu/cistern/internal/handlers/huggingface"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

// HF 优先于 Docker：无 tag 的 owner/repo 只归 HF（Docker 不认裸名）。
// 与 Go module / digest 的形态冲突由 ParseRepoRef 正规则消化，不依赖其它平台。
const prefetchPriorityHF = 100

func (p *HuggingFacePlatform) PrefetchPriority() int { return prefetchPriorityHF }

func (p *HuggingFacePlatform) OwnsPrefetchItem(item string) bool {
	item = strings.TrimSpace(item)
	if item == "" {
		return false
	}
	if hfhandler.IsHuggingFaceArtifactURL(item) {
		return true
	}
	if strings.HasPrefix(item, "http://") || strings.HasPrefix(item, "https://") {
		if u, err := url.Parse(item); err == nil && u.Path != "" {
			if hfhandler.IsPackagePath(u.Path) || hfhandler.IsAPIPath(u.Path) {
				return true
			}
		}
		_, _, ok := hfhandler.SplitRepoFileSelector(item)
		return ok
	}
	_, _, ok := hfhandler.SplitRepoFileSelector(item)
	return ok
}

func (p *HuggingFacePlatform) ExpandPrefetchItem(env platform.PrefetchExpandEnv, item string) ([]string, error) {
	if strings.HasPrefix(item, "http://") || strings.HasPrefix(item, "https://") {
		if u, err := url.Parse(item); err == nil && u.Path != "" {
			if hfhandler.IsPackagePath(u.Path) || hfhandler.IsAPIPath(u.Path) {
				return []string{item}, nil
			}
		}
		if hfhandler.IsHuggingFaceArtifactURL(item) {
			return []string{item}, nil
		}
	}
	ref, selector, ok := hfhandler.SplitRepoFileSelector(item)
	if !ok {
		return nil, fmt.Errorf("无效 huggingface 仓库引用: %s", item)
	}
	pcfg, ok := env.Cfg.Platforms["huggingface"]
	if !ok || !pcfg.Enabled {
		return nil, fmt.Errorf("huggingface 模块未启用")
	}
	up := strings.TrimRight(strings.TrimSpace(pcfg.Upstream), "/")
	if up == "" {
		return nil, fmt.Errorf("huggingface 未配置上游")
	}
	fileUp := strings.TrimRight(strings.TrimSpace(pcfg.FileUpstream), "/")
	if fileUp == "" {
		return nil, fmt.Errorf("huggingface 未配置文件上游")
	}
	treeURL := hfhandler.TreeAPIURL(up, ref.RepoType, ref.ID, ref.Revision)
	headers := http.Header{}
	_ = p.InjectUpstreamAuth(env.Ctx, headers, env.Cfg, "")
	var status int
	var respHeader http.Header
	var body []byte
	var getErr error
	for attempt := 0; attempt < 3; attempt++ {
		status, respHeader, body, getErr = env.Backend.ProxyBytes(env.Ctx, http.MethodGet, treeURL, headers, nil, "huggingface", true)
		if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
			break
		}
		if attempt == 2 {
			break
		}
		wait := time.Duration(attempt+1) * time.Second
		if seconds, err := strconv.Atoi(respHeader.Get("Retry-After")); err == nil && seconds > 0 {
			wait = time.Duration(seconds) * time.Second
		}
		if wait > 30*time.Second {
			wait = 30 * time.Second
		}
		select {
		case <-env.Ctx.Done():
			return nil, env.Ctx.Err()
		case <-time.After(wait):
		}
	}
	if getErr != nil || status < 200 || status >= 300 {
		return nil, fmt.Errorf("hf tree %s: status=%d err=%v", treeURL, status, getErr)
	}
	ct := hfhandler.DetectContentType("/api/", respHeader.Get("Content-Type"), body)
	key := "huggingface:index:" + cache.KeyFromURL(treeURL)
	if _, err := env.Backend.PutBytes(key, body, ct, env.Cfg.Cache.IndexTTLSeconds, cache.Meta{
		SourceURL:    treeURL,
		Kind:         "index",
		UpstreamETag: respHeader.Get("ETag"),
	}); err != nil && env.Log != nil {
		env.Log.Warn("hf tree cache put failed", zap.String("key", key), zap.Error(err))
	}
	entries, err := hfhandler.ParseTreeEntries(body)
	if err != nil {
		return nil, fmt.Errorf("hf tree parse: %w", err)
	}
	// tree 里的 oid 就是内容摘要：LFS 文件是 sha256，普通文件是 git blob 对象 ID。
	// 记下来，预取下载时即可校验，不必等 X-Linked-Etag（非 LFS 文件根本没有）。
	digests := make(map[string]string, len(entries))
	for _, e := range entries {
		if d, ok := hfhandler.EntryDigest(e); ok {
			digests[e.Path] = d
		}
	}
	files := hfhandler.FilePathsFromTree(entries)
	urls := make([]string, 0, len(files))
	for _, fp := range files {
		if !hfhandler.MatchesFileSelector(fp, selector) {
			continue
		}
		u := hfhandler.ResolveFileURL(fileUp, ref.RepoType, ref.ID, ref.Revision, fp)
		// 只有钉死在提交号上的 revision 才能记住摘要：main 等分支会随上游更新变化，
		// 记住旧摘要会让下一次正常更新被误判成哈希不符。LFS 文件的 oid 是 sha256，
		// 非 LFS 的 git blob ID 交给下载时的 HEAD ETag 兜底，这里都不落表。
		if d := digests[fp]; len(d) == 64 && u != "" && hfhandler.PinnedRevision(ref.Revision) {
			env.Backend.RememberDigest(u, d)
		}
		urls = append(urls, u)
	}
	if len(urls) == 0 && selector != "" {
		return nil, fmt.Errorf("hf file not found: %s", selector)
	}
	if env.Log != nil {
		env.Log.Info("prefetch huggingface resolved",
			zap.String("repo", ref.ID),
			zap.String("type", ref.RepoType),
			zap.String("revision", ref.Revision),
			zap.Int("files", len(urls)),
		)
	}
	return urls, nil
}
