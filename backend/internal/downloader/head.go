package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// Head 探测上游文件大小（用于 boost / 分片 / Docker descriptor 校验）。
// 成功时保证 size>0；拿不到有效大小则返回 error（绝不把 -1/0 当成功）。
func (e *Engine) Head(ctx context.Context, rawURL string, headers http.Header) (int64, string, string, error) {
	return e.head(ctx, Options{URL: rawURL, Headers: headers})
}

// HeadWithETag also returns the final response validator for mutable artifacts.
func (e *Engine) HeadWithETag(ctx context.Context, rawURL string, headers http.Header) (int64, string, error) {
	size, _, _, etag, err := e.headWithETag(ctx, Options{URL: rawURL, Headers: headers})
	return size, etag, err
}

func (e *Engine) head(ctx context.Context, opt Options) (int64, string, string, error) {
	size, ct, finalURL, _, err := e.headWithETag(ctx, opt)
	return size, ct, finalURL, err
}

// HeadProbe 探测大小/类型/最终 URL，并带回上游声明的内容摘要（HF 的 X-Linked-Etag）。
// 代理层用它为后续并行下载准备 LinkedDigest，避免再发一次 HEAD。
func (e *Engine) HeadProbe(ctx context.Context, rawURL string, headers http.Header) (int64, string, string, string, error) {
	r, err := e.headProbe(ctx, Options{URL: rawURL, Headers: headers})
	return r.Size, r.CT, r.FinalURL, r.LinkedDigest, err
}

// HeadProbeMeta 同 HeadProbe，另外带回 ETag（HF 对非 LFS 文件返回的是 git blob 对象 ID）。
func (e *Engine) HeadProbeMeta(ctx context.Context, rawURL string, headers http.Header) (int64, string, string, string, string, error) {
	r, err := e.headProbe(ctx, Options{URL: rawURL, Headers: headers})
	return r.Size, r.CT, r.FinalURL, r.LinkedDigest, r.ETag, err
}

func (e *Engine) headWithETag(ctx context.Context, opt Options) (int64, string, string, string, error) {
	r, err := e.headProbe(ctx, opt)
	return r.Size, r.CT, r.FinalURL, r.ETag, err
}

// headResult HEAD 探测结果。LinkedDigest 是上游声明的内容 sha256（仅 HF LFS/Xet 提供）。
type headResult struct {
	Size         int64
	CT           string
	FinalURL     string
	ETag         string
	LinkedDigest string
}

func (e *Engine) headProbe(ctx context.Context, opt Options) (headResult, error) {
	ctx, hubMeta := WithHubFileMeta(ctx)
	// 使用独立的 headClient，不复用连接池，避免卡死连接阻塞
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, opt.URL, nil)
	if err != nil {
		return headResult{}, err
	}
	copyHeaders(req, opt.Headers)
	req.Header.Del("Accept-Encoding")
	resp, err := e.headClient.Do(req)
	if err != nil {
		return headResult{}, wrapClassified(err, false)
	}
	finalURL := resp.Request.URL.String()
	ct := resp.Header.Get("Content-Type")
	etag := resp.Header.Get("ETag")
	// 最终响应通常是 CDN/CAS，内容摘要在重定向链的 Hub 响应上，交给收集器兜底
	linked := linkedDigest(resp.Header, hubMeta)
	status := resp.StatusCode
	cl := resp.ContentLength
	_ = resp.Body.Close()
	if status >= 400 {
		return headResult{}, statusError(status, resp.Header, opt.OnAuthFail != nil)
	}
	if cl > 0 {
		return headResult{Size: cl, CT: ct, FinalURL: finalURL, ETag: etag, LinkedDigest: linked}, nil
	}
	// 无 Content-Length：用 Range bytes=0-0 从 Content-Range 解析 total（containerd 依赖真实 size）
	size, rangeCT, rangeURL, rangeETag, rangeErr := e.headSizeViaRangeETag(ctx, opt)
	if rangeErr != nil {
		var upstreamFailure *FailError
		if errors.As(rangeErr, &upstreamFailure) && upstreamFailure.Status != 0 {
			return headResult{}, rangeErr
		}
		if cl == 0 {
			return headResult{}, fmt.Errorf("HEAD %s: content size of zero", opt.URL)
		}
		return headResult{}, fmt.Errorf("HEAD %s: missing content length: %w", opt.URL, rangeErr)
	}
	if rangeCT != "" {
		ct = rangeCT
	}
	if rangeURL != "" {
		finalURL = rangeURL
	}
	if rangeETag != "" {
		etag = rangeETag
	}
	return headResult{Size: size, CT: ct, FinalURL: finalURL, ETag: etag, LinkedDigest: linked}, nil
}

// contentDigestClaim 取上游声明的内容摘要（sha256 hex）。
// Hugging Face 的 LFS/Xet 文件在 X-Linked-Etag 里给出 git LFS oid（= 文件 sha256），
// 而 ETag 是 Xet 的 CAS 哈希——只用于定位对象，不能当内容摘要。
func contentDigestClaim(h http.Header) string {
	for _, key := range []string{"X-Linked-Etag", "X-Linked-Digest"} {
		if d := digestFromLinkedValue(h.Get(key)); d != "" {
			return d
		}
	}
	return ""
}

// linkedDigest 先看最终响应头，再看重定向链上收集到的 Hub 头（CDN 跳过后往往只剩前者为空）。
func linkedDigest(h http.Header, hubMeta *HubFileMeta) string {
	if d := contentDigestClaim(h); d != "" {
		return d
	}
	if hubMeta != nil {
		return digestFromLinkedValue(hubMeta.GetLinkedEtag())
	}
	return ""
}

func digestFromLinkedValue(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	v = strings.TrimPrefix(v, "W/")
	v = strings.Trim(v, `"`)
	v = strings.TrimPrefix(v, "sha256:")
	return trustedSHA256Hex(v)
}

func trustedSHA256Hex(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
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

// headSizeViaRange 发 Range: bytes=0-0，从 Content-Range 解析总长度。
func (e *Engine) headSizeViaRange(ctx context.Context, opt Options) (int64, string, string, error) {
	size, ct, u, _, err := e.headSizeViaRangeETag(ctx, opt)
	return size, ct, u, err
}

func (e *Engine) headSizeViaRangeETag(ctx context.Context, opt Options) (int64, string, string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, opt.URL, nil)
	if err != nil {
		return 0, "", "", "", err
	}
	copyHeaders(req, opt.Headers)
	req.Header.Del("Accept-Encoding")
	req.Header.Set("Range", "bytes=0-0")
	resp, err := e.headClient.Do(req)
	if err != nil {
		return 0, "", "", "", wrapClassified(err, false)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		if resp.StatusCode >= 400 {
			return 0, "", "", "", statusError(resp.StatusCode, resp.Header, opt.OnAuthFail != nil)
		}
		return 0, "", "", "", fmt.Errorf("Range probe unexpected status %s", resp.Status)
	}
	size := parseContentRangeTotal(resp.Header.Get("Content-Range"))
	if size <= 0 && resp.ContentLength > 0 && resp.StatusCode == http.StatusOK {
		// 上游忽略 Range 回了整包：CL 即总长
		size = resp.ContentLength
	}
	if size <= 0 {
		return 0, "", "", "", fmt.Errorf("Range probe: cannot resolve size")
	}
	return size, resp.Header.Get("Content-Type"), resp.Request.URL.String(), resp.Header.Get("ETag"), nil
}

// parseContentRangeTotal 解析 Content-Range: bytes start-end/total；* 或无效返回 -1。
func parseContentRangeTotal(cr string) int64 {
	cr = strings.TrimSpace(cr)
	if cr == "" {
		return -1
	}
	i := strings.LastIndexByte(cr, '/')
	if i < 0 || i+1 >= len(cr) {
		return -1
	}
	total := strings.TrimSpace(cr[i+1:])
	if total == "*" || total == "" {
		return -1
	}
	n, err := strconv.ParseInt(total, 10, 64)
	if err != nil || n <= 0 {
		return -1
	}
	return n
}
