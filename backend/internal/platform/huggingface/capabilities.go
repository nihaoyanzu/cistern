package huggingface

import (
	"context"
	"net/http"
	"strings"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/gitsha1"
	hfhandler "github.com/nihaoyanzu/cistern/internal/handlers/huggingface"
)

func (p *HuggingFacePlatform) InjectUpstreamAuth(_ context.Context, headers http.Header, cfg config.Config, _ string) error {
	pcfg := cfg.Platforms["huggingface"]
	tok := strings.TrimSpace(pcfg.UpstreamToken)
	if tok == "" {
		return nil
	}
	headers.Set("Authorization", "Bearer "+tok)
	return nil
}

func (p *HuggingFacePlatform) PackageCacheIdentity(_, targetURL string, reqHeader http.Header, defaultKey string) (string, string) {
	// 固定 hf:pkg: + KeyFromURL(origURL)。勿用请求头 X-Linked-Etag 换键：
	// huggingface_hub 交互下载常带 Linked-Etag，旧逻辑会落到 hf:blob:…；
	// 预取展开无此头仍用 hf:pkg:…，大文件交互下完后预取会整包重下，且两套键无法互相命中。
	_ = targetURL
	_ = reqHeader
	return "hf:pkg:" + defaultKey, ""
}

func (p *HuggingFacePlatform) DetectIndexContentType(upstreamCT, _ string, body []byte) string {
	return hfhandler.DetectContentType("", upstreamCT, body)
}

// ExpectedDigestFromHead 用上游 ETag 推导期望摘要。
// HF 对非 LFS 文件返回的 ETag 是 git blob 对象 ID（40 位 sha1），
// 对 LFS/Xet 文件则是 CAS 哈希、不能当内容摘要——那种情况已经由 X-Linked-Etag 覆盖，
// 调用方也只在没有 LinkedDigest 时才会问到这里。
func (p *HuggingFacePlatform) ExpectedDigestFromHead(reqPath, etag string) string {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(etag), `"`))
	if !gitsha1.Valid(h) {
		return ""
	}
	ref, file, ok := hfhandler.ParseFileURL(reqPath)
	if !ok || file == "" {
		return ""
	}
	d := "git-sha1:" + h
	// 只有固定在提交号上的 revision 才能长期记住摘要；main 等可变分支每次以 HEAD 为准。
	if hfhandler.PinnedRevision(ref.Revision) {
		downloader.RememberDigestValue(reqPath, d)
	}
	return d
}
