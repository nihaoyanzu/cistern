package downloader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/metrics"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

const (
	// 略低于 pip 默认 Read timeout（约 15s），卡顿即取消上游并用 Range 续传
	streamStallTimeout = 10 * time.Second
	streamFlushEvery   = 64 * 1024
	streamMaxResume    = 12
)

const interactiveStreamMaxWall = 2 * time.Hour
const interactiveStreamMaxWallHard = 48 * time.Hour

func interactiveStreamWall(opt Options) time.Duration {
	wall := interactiveStreamMaxWall
	// 大文件按约 1MiB/s 估算超时（再留 2 倍余量），避免 HF GGUF 等超过 2h 被掐断后永不入库
	if opt.HasKnownSize && opt.KnownSize > 1<<30 {
		sec := opt.KnownSize / (1 << 20) * 2
		if sec < 1 {
			sec = 1
		}
		need := time.Duration(sec) * time.Second
		if need > wall {
			wall = need
		}
	}
	if wall > interactiveStreamMaxWallHard {
		wall = interactiveStreamMaxWallHard
	}
	return wall
}

func (e *Engine) streamToClientAndCache(ctx context.Context, w http.ResponseWriter, opt Options) (*cache.Entry, string, int64, error) {
	opt.DeleteEpoch = e.cache.BeginGuardedWrite(opt.CacheKey)
	defer e.cache.EndGuardedWrite(opt.CacheKey)
	// 交互传体绝对上限，防止 Timeout=0 僵尸连接
	if !opt.Prefetch {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, interactiveStreamWall(opt))
		defer cancel()
	}
	ctx, hubMeta := WithHubFileMeta(ctx)
	// 下载全程占写租约，Clear 会等到本请求结束且拒绝入库
	if err := e.cache.HoldWrite(); err != nil {
		return nil, "", 0, err
	}
	defer e.cache.ReleaseWrite()
	pl := e.limiters.Get(opt.Platform)
	if pl == nil {
		return nil, "", 0, fmt.Errorf("no rate limiter for platform %s", opt.Platform)
	}
	if err := pl.AcquireTask(ctx, opt.Boost, !opt.Prefetch); err != nil {
		return nil, "", 0, err
	}
	defer pl.ReleaseTask(opt.Boost)
	notifyAcquired(opt)
	if err := pl.AcquireConn(ctx, !opt.Prefetch); err != nil {
		return nil, "", 0, err
	}
	defer pl.ReleaseConn()

	idle := 0.3
	if e.idleRatio != nil {
		idle = e.idleRatio()
	}

	// docker 或带期望摘要：边下边 hash，结束不匹配则掐连接且不入库
	opt.resolveExpectedDigest()
	var streamHash hash.Hash
	if opt.Platform == "docker" || strings.TrimSpace(opt.ExpectedSHA256) != "" {
		streamHash = sha256.New()
	}

	dataPath, metaPath := e.partialPaths(opt.CacheKey)

	knownSize := int64(-1)
	if opt.HasKnownSize && opt.KnownSize > 0 {
		knownSize = opt.KnownSize
	}
	// 本次 HEAD 失败/被跳过时，用上次记下的总长继续续传
	if knownSize <= 0 {
		if m, ok := readPartialMeta(metaPath); ok && m.Size > 0 {
			knownSize = m.Size
		}
	}

	// 总长未知（npm/goproxy 等跳过 HEAD 的平台）时无法用本地半成品拼 Range：
	// 直接把客户端的单区间转给上游，既不整包回源，也不写缓存。
	// bytes=0- 视为整包请求，走正常下载入库。
	if knownSize <= 0 && strings.TrimSpace(opt.RangeHeader) != "" {
		if s, en, ok := parseOpenRange(opt.RangeHeader); ok && !(s == 0 && en < 0) {
			return e.serveRangePassthrough(ctx, w, opt, pl, s, en, 0)
		}
	}

	// 客户端 Range：只支持单区间。spanEnd<0 表示「到文件尾/未知总长」。
	spanStart, spanEnd := int64(0), int64(-1)
	if knownSize > 0 {
		spanEnd = knownSize - 1
	}
	rangeBounded := false
	if knownSize > 0 && strings.TrimSpace(opt.RangeHeader) != "" {
		s, en, ok, rerr := parseSingleRange(opt.RangeHeader, knownSize)
		if rerr != nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", knownSize))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return nil, "", 0, nil
		}
		if ok {
			spanStart, spanEnd = s, en
			rangeBounded = en < knownSize-1
		}
	}

	// 只取文件中段（不是到文件尾）：客户端在做探测/片段请求。
	// 绝不能为了 1KB 去把整个 38GB 文件拉一遍——半成品已覆盖就直接回盘，否则原样透传 Range。
	if rangeBounded {
		if pf, _ := openPartial(dataPath, metaPath, knownSize, opt.IdentityETag); pf != nil {
			if pf.Len > spanEnd {
				err := servePartialSpan(w, pf, spanStart, spanEnd, opt.Boost)
				_ = pf.Close()
				return nil, "", 0, err
			}
			_ = pf.Close()
		}
		return e.serveRangePassthrough(ctx, w, opt, pl, spanStart, spanEnd, knownSize)
	}

	var pf *partialFile
	if knownSize > 0 {
		pf, _ = openPartial(dataPath, metaPath, knownSize, opt.IdentityETag)
	}
	if pf != nil && spanStart-pf.Len > partialResumeGapLimit {
		// 客户端要的位置比本地半成品超前太多：先把它要的区间原样透传过去，
		// 否则客户端得等我们把中间的洞补完才收到第一个字节。
		_ = pf.Close()
		return e.serveRangePassthrough(ctx, w, opt, pl, spanStart, knownSize-1, knownSize)
	}
	var f *os.File
	if pf != nil {
		f = pf.f
		if opt.IdentityETag == "" {
			opt.IdentityETag = pf.ETag
		}
		if opt.ContentType == "" {
			opt.ContentType = pf.ContentType
		}
	} else {
		nf, cerr := os.Create(dataPath)
		if cerr != nil {
			return nil, "", 0, cerr
		}
		f = nf
		pf = &partialFile{f: nf, dataPath: dataPath, metaPath: metaPath, Size: knownSize}
	}

	written := pf.Len
	// 续传时 streamHash 只覆盖新字节，不能作为整文件摘要使用
	resumed := written > 0
	size := knownSize
	ct := opt.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}

	// 收尾：成功则入库、内容不可信则丢弃、普通失败则保留进度供下次续传
	committed := false
	discard := false
	defer func() {
		if pf == nil {
			return
		}
		switch {
		case committed:
			pf.RemoveMeta()
			_ = pf.Close()
		case discard:
			pf.Discard()
		default:
			if written < minKeepPartialBytes {
				pf.Discard()
			} else {
				_ = pf.Sync(written)
				_ = pf.Close()
			}
		}
		pf = nil
	}()

	headerWritten := false
	writeHeaders := func(final http.Header) {
		if headerWritten {
			return
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("X-Cache", "MISS")
		w.Header().Set("X-Cistern-Strategy", "stream")
		if opt.Boost {
			w.Header().Set("X-Cistern-Boost", "1")
		}
		if pf.Len > 0 {
			w.Header().Set("X-Cistern-Resume", strconv.FormatInt(pf.Len, 10))
		}
		ApplyHubFileMetaHeaders(w, hubMeta, final)
		switch {
		case size > 0 && spanStart > 0:
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", spanStart, spanEnd, size))
			w.Header().Set("Content-Length", strconv.FormatInt(spanEnd-spanStart+1, 10))
			w.WriteHeader(http.StatusPartialContent)
		case size > 0:
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
		headerWritten = true
	}

	spaceChecked := false
	ensureSpace := func(total int64) error {
		if spaceChecked || total <= 0 {
			return nil
		}
		if err := e.cache.EnsureSpace(total - written); err != nil {
			return fail(CodeDiskFull, err.Error(), ClassHard, err)
		}
		spaceChecked = true
		return nil
	}
	if err := ensureSpace(knownSize); err != nil {
		return nil, ct, written, err
	}

	// 已有半成品覆盖到的部分先直接从盘上发给客户端，后续再接着向上游要
	if pf.Len > spanStart && size > 0 {
		headEnd := pf.Len - 1
		if spanEnd >= 0 && headEnd > spanEnd {
			headEnd = spanEnd
		}
		if headEnd >= spanStart {
			writeHeaders(nil)
			if _, err := f.Seek(spanStart, io.SeekStart); err != nil {
				return nil, ct, written, err
			}
			if _, err := copyFlushN(w, f, headEnd-spanStart+1); err != nil {
				// 客户端断开：半成品留在盘上，下次请求从断点继续
				_, _ = f.Seek(written, io.SeekStart)
				return nil, ct, written, err
			}
			if _, err := f.Seek(written, io.SeekStart); err != nil {
				return nil, ct, written, err
			}
		}
	}

	completed := size > 0 && written >= size // 上次已下完但没入库：无需再碰上游
	for attempt := 0; attempt < streamMaxResume && !completed; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, ct, written, err
		}

		headers := cloneHeader(opt.Headers)
		if written > 0 {
			headers.Set("Range", fmt.Sprintf("bytes=%d-", written))
		}

		// 建连/等响应头走父 ctx（由 Transport.ResponseHeaderTimeout 约束），
		// stall 看门狗只盯 body 读取，避免把慢握手误判为可续传取消。
		resp, err := e.doGET(ctx, http.MethodGet, opt.URL, headers, 3)
		if err != nil {
			if err := ctx.Err(); err != nil {
				return nil, ct, written, err
			}
			cl := ClassOf(err)
			if written > 0 && (cl == ClassTransient || isTransientNetErr(err)) {
				if e.log != nil {
					e.log.Warn("stream resume after request error",
						zap.Int64("offset", written),
						zap.Int("attempt", attempt+1),
						zap.Error(err),
					)
				}
				time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
				metrics.DownloadResumesTotal.Inc()
				continue
			}
			return nil, ct, written, wrapClassified(err, opt.OnAuthFail != nil)
		}

		if resp.StatusCode >= 400 {
			_ = resp.Body.Close()
			return nil, ct, written, statusError(resp.StatusCode, resp.Header, opt.OnAuthFail != nil)
		}
		// 没请求 Range 却收到 206：body 只是片段，绝不能当成整个文件入库。
		// （客户端 Range 曾被透传给上游，导致 1KB 的 npm 包被缓存成完整 tarball）
		if written == 0 && resp.StatusCode == http.StatusPartialContent {
			_ = resp.Body.Close()
			return nil, ct, written, &FailError{
				Code: CodeContentChanged, Msg: "upstream returned partial content for a full request",
				Class: ClassTransient, Cause: errContentChanged,
			}
		}

		if rh := resp.Header.Get("Content-Type"); rh != "" {
			ct = rh
		}
		if (opt.Kind == "package" || opt.Kind == "") && isHTMLContentType(ct) {
			_ = resp.Body.Close()
			// 上游改成了错误页：半成品与它不再对应，直接作废
			discard = true
			if headerWritten {
				abortHTTPBody(w)
			}
			return nil, ct, written, fmt.Errorf("upstream returned HTML, not a package file")
		}
		// Docker blob 不应是 JSON manifest/错误页
		if opt.Platform == "docker" && written == 0 && looksLikeDockerNonBlobJSON(ct) {
			_ = resp.Body.Close()
			return nil, ct, written, fmt.Errorf("upstream returned JSON/manifest for docker blob (not a layer)")
		}
		if written == 0 && !headerWritten {
			getCL := resp.ContentLength
			if getCL <= 0 {
				if linked := parseLinkedSize(resp.Header.Get("X-Linked-Size")); linked > 0 {
					getCL = linked
				}
			}
			if getCL > 0 {
				if knownSize > 0 && getCL != knownSize {
					_ = resp.Body.Close()
					return nil, ct, written, &FailError{
						Code: CodeContentChanged, Msg: fmt.Sprintf("upstream size mismatch: head=%d get=%d", knownSize, getCL),
						Class: ClassContentChanged, Cause: errContentChanged,
					}
				}
				size = getCL
			} else if knownSize > 0 {
				size = knownSize
			}
			if et := resp.Header.Get("ETag"); et != "" && opt.IdentityETag == "" {
				opt.IdentityETag = et
			}
		} else {
			// 续传：确认上游内容没换过，否则拼接出来的文件是脏的
			if got := resp.Header.Get("ETag"); opt.IdentityETag != "" && etagChanged(opt.IdentityETag, got) {
				if e.log != nil {
					e.logETagMismatch(opt, resp, "stream", opt.IdentityETag, got, written)
				}
				_ = resp.Body.Close()
				discard = true
				if headerWritten {
					abortHTTPBody(w)
				}
				return nil, ct, written, &FailError{Code: CodeContentChanged, Msg: "etag changed", Class: ClassContentChanged, Cause: errContentChanged}
			}
			if total := parseContentRangeTotal(resp.Header.Get("Content-Range")); total > 0 && knownSize > 0 && total != knownSize {
				_ = resp.Body.Close()
				discard = true
				if headerWritten {
					abortHTTPBody(w)
				}
				return nil, ct, written, &FailError{
					Code: CodeContentChanged, Msg: fmt.Sprintf("upstream size changed during resume: %d -> %d", knownSize, total),
					Class: ClassContentChanged, Cause: errContentChanged,
				}
			}
		}
		// 禁止向客户端声明 CL=0（containerd size of zero）
		if !headerWritten && size == 0 {
			_ = resp.Body.Close()
			return nil, ct, written, fmt.Errorf("upstream content size of zero")
		}
		// 已知总长且还没落地数据：先确认磁盘放得下，避免边发边写把盘写满
		if err := ensureSpace(size); err != nil {
			_ = resp.Body.Close()
			return nil, ct, written, err
		}
		if opt.LinkedDigest == "" {
			opt.LinkedDigest = linkedDigest(resp.Header, hubMeta)
		}
		if pf.ETag == "" {
			pf.ETag = strings.TrimSpace(resp.Header.Get("ETag"))
		}
		if pf.ContentType == "" {
			pf.ContentType = ct
		}
		if written > 0 && resp.StatusCode == http.StatusOK {
			if _, skipErr := io.CopyN(io.Discard, resp.Body, written); skipErr != nil {
				_ = resp.Body.Close()
				if err := ctx.Err(); err != nil {
					return nil, ct, written, err
				}
				if isTransientNetErr(skipErr) || errors.Is(skipErr, io.EOF) {
					time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
					metrics.DownloadResumesTotal.Inc()
					continue
				}
				return nil, ct, written, skipErr
			}
		} else if written > 0 && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, ct, written, fmt.Errorf("unexpected resume status %s", resp.Status)
		}

		writeHeaders(resp.Header)

		reqCtx, reqCancel := context.WithCancel(ctx)
		var lastProgress atomic.Int64
		lastProgress.Store(time.Now().UnixNano())
		watchDone := make(chan struct{})
		go func(body io.ReadCloser) {
			defer close(watchDone)
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-reqCtx.Done():
					return
				case <-t.C:
					last := time.Unix(0, lastProgress.Load())
					if time.Since(last) >= streamStallTimeout {
						_ = body.Close()
						reqCancel()
						return
					}
				}
			}
		}(resp.Body)

		body := &stallAwareBody{ctx: reqCtx, body: resp.Body}
		n, copyErr := e.copyStreamToClientAndFile(ctx, w, f, body, pl, opt.Prefetch, idle, &lastProgress, streamHash, written, spanStart, spanEnd)
		_ = resp.Body.Close()
		reqCancel()
		<-watchDone
		written += n
		pf.MaybeSync(written)

		if copyErr == nil {
			completed = true
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, ct, written, err
		}
		if errors.Is(copyErr, errClientGone) {
			return nil, ct, written, fail(CodeCancelled, "client disconnected during download", ClassCancel, copyErr)
		}
		if errors.Is(copyErr, errUpstreamStall) || isTransientNetErr(copyErr) {
			if errors.Is(copyErr, errUpstreamStall) {
				e.gov.ObserveStall(hostKey(opt.URL))
			}
			if e.log != nil {
				e.log.Warn("stream resume after stall",
					zap.Int64("offset", written),
					zap.Int("attempt", attempt+1),
					zap.Error(copyErr),
				)
			}
			time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
			metrics.DownloadResumesTotal.Inc()
			continue
		}
		return nil, ct, written, wrapClassified(copyErr, opt.OnAuthFail != nil)
	}

	if !completed {
		e.gov.ObserveStall(hostKey(opt.URL))
		err := fail(CodeStalled, fmt.Sprintf("incomplete download: got %d after %d resume attempts", written, streamMaxResume), ClassTransient, errUpstreamStall)
		if headerWritten {
			abortHTTPBody(w)
		}
		return nil, ct, written, err
	}
	if size > 0 && written != size {
		err := fmt.Errorf("incomplete download: got %d want %d", written, size)
		if headerWritten {
			abortHTTPBody(w)
		}
		return nil, ct, written, err
	}
	// 先落盘再入库，并让 meta 失效（数据紧接着会被 Put 移走）
	if err := pf.Sync(written); err != nil {
		discard = true
		return nil, ct, written, err
	}
	if err := f.Close(); err != nil {
		discard = true
		return nil, ct, written, err
	}
	pf.RemoveMeta()

	opt.resolveExpectedDigest()
	digest := opt.ExpectedSHA256
	digestTrusted := false
	if !resumed && streamHash != nil && strings.TrimSpace(opt.ExpectedSHA256) != "" {
		sum := hex.EncodeToString(streamHash.Sum(nil))
		exp := strings.ToLower(strings.TrimSpace(opt.ExpectedSHA256))
		if len(exp) == 64 && !strings.EqualFold(sum, exp) {
			err := fmt.Errorf("digest mismatch: want %s got %s", exp, sum)
			if headerWritten {
				abortHTTPBody(w)
			}
			discard = true
			return nil, ct, written, &FailError{Code: CodeDigestMismatch, Msg: err.Error(), Class: ClassContentChanged, Cause: errDigestMismatch}
		}
		if len(exp) == 64 {
			digest = strings.ToLower(sum)
			RememberDigest(opt.metaSource(), digest)
			digestTrusted = true // 边下边 hash 已校验，勿再整文件重读
		}
	}
	// 流式路径已用 streamHash 校验过时跳过 verifyAndRemember，避免大文件客户端下完后还卡数十分钟才 Put
	if !digestTrusted {
		sum, err := verifyAndRemember(dataPath, opt)
		if err != nil {
			if headerWritten {
				abortHTTPBody(w)
			}
			discard = true
			return nil, ct, written, &FailError{Code: CodeDigestMismatch, Msg: err.Error(), Class: ClassContentChanged, Cause: errDigestMismatch}
		}
		if sum != "" {
			// 入库统一用 sha256，避免 cache.Put 再整文件重算
			digest = sum
			digestTrusted = true
		}
	}

	repoCommit, _, _ := hubMeta.snapshot()
	entry, err := e.cache.Put(opt.CacheKey, dataPath, ct, opt.TTLSeconds, cache.Meta{
		SourceURL:      opt.metaSource(),
		Kind:           opt.metaKind(),
		Digest:         digest,
		UpstreamDigest: opt.upstreamDigestForMeta(),
		DigestTrusted:  digestTrusted,
		DeleteEpoch:    opt.DeleteEpoch,
		GuardDelete:    true,
		RepoCommit:     repoCommit,
	})
	if err != nil {
		discard = true
		return nil, ct, written, err
	}
	committed = true
	RememberVerifiedFile(entry.FilePath, entry.Digest)
	return entry, ct, written, nil
}

// servePartialSpan 用半成品满足一个完全落在可信前缀内的 Range，不触碰上游、不入库。
func servePartialSpan(w http.ResponseWriter, pf *partialFile, start, end int64, boost bool) error {
	if _, err := pf.f.Seek(start, io.SeekStart); err != nil {
		return err
	}
	ct := pf.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("X-Cache", "PARTIAL")
	w.Header().Set("X-Cistern-Strategy", "partial")
	if boost {
		w.Header().Set("X-Cistern-Boost", "1")
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, pf.Size))
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	w.WriteHeader(http.StatusPartialContent)
	_, err := copyFlushN(w, pf.f, end-start+1)
	return err
}

// serveRangePassthrough 把客户端的单区间请求转给上游并直接透传，不写缓存。
// end < 0 表示「到文件尾」；total <= 0 表示总长未知（由上游的 Content-Range/Length 补齐）。
// 用于「探测式 Range」以及客户端续传点远超本地进度的情况，避免为了局部数据整包回源。
func (e *Engine) serveRangePassthrough(ctx context.Context, w http.ResponseWriter, opt Options, pl *ratelimit.PlatformLimiter, start, end, total int64) (*cache.Entry, string, int64, error) {
	headers := cloneHeader(opt.Headers)
	if end >= 0 {
		headers.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	} else {
		headers.Set("Range", fmt.Sprintf("bytes=%d-", start))
	}
	resp, err := e.doGET(ctx, http.MethodGet, opt.URL, headers, 3)
	if err != nil {
		return nil, "", 0, wrapClassified(err, opt.OnAuthFail != nil)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		if total > 0 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		}
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return nil, "", 0, nil
	case resp.StatusCode >= 400:
		return nil, "", 0, statusError(resp.StatusCode, resp.Header, opt.OnAuthFail != nil)
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = opt.ContentType
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	ctTotal := total
	if v := parseContentRangeTotal(resp.Header.Get("Content-Range")); v > 0 {
		ctTotal = v
	}
	skip := int64(0)
	ignoredRange := resp.StatusCode != http.StatusPartialContent
	if ignoredRange {
		// 上游忽略 Range 回了整份：丢掉前缀再发
		skip = start
		if ctTotal <= 0 && resp.ContentLength > 0 {
			ctTotal = resp.ContentLength
		}
	}
	rangeEnd := end
	if rangeEnd < 0 && ctTotal > 0 {
		rangeEnd = ctTotal - 1
	}
	if ctTotal > 0 && rangeEnd > ctTotal-1 {
		rangeEnd = ctTotal - 1
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("X-Cache", "MISS")
	w.Header().Set("X-Cistern-Strategy", "range")
	if opt.Boost {
		w.Header().Set("X-Cistern-Boost", "1")
	}
	var length int64 = -1
	if rangeEnd < 0 {
		// 既没有上界也拿不到总长：只能按整份文件回 200（忽略 Range 是允许的）
		skip = 0
		if resp.ContentLength > 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
		}
		ApplyHubFileMetaHeaders(w, HubFileMetaFrom(ctx), resp.Header)
		w.WriteHeader(http.StatusOK)
	} else {
		length = rangeEnd - start + 1
		if ctTotal > 0 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, rangeEnd, ctTotal))
		}
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		ApplyHubFileMetaHeaders(w, HubFileMetaFrom(ctx), resp.Header)
		w.WriteHeader(http.StatusPartialContent)
	}
	if skip > 0 {
		skipped, err := io.CopyN(io.Discard, resp.Body, skip)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, ct, 0, wrapClassified(err, false)
		}
		if skipped < skip {
			return nil, ct, 0, io.ErrUnexpectedEOF
		}
	}
	buf := make([]byte, 32*1024)
	var copied int64
	for length < 0 || copied < length {
		want := int64(len(buf))
		if length >= 0 && length-copied < want {
			want = length - copied
		}
		n, rerr := resp.Body.Read(buf[:want])
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return nil, ct, copied, werr
			}
			copied += int64(n)
			if e.traffic != nil {
				e.traffic.AddDownload(int64(n))
			}
			if err := pl.WaitNClass(ctx, n, ratelimit.ClassInteractive); err != nil {
				return nil, ct, copied, err
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return nil, ct, copied, wrapClassified(rerr, false)
		}
	}
	flushWriter(w)
	if length >= 0 && copied < length {
		return nil, ct, copied, io.ErrUnexpectedEOF
	}
	return nil, ct, copied, nil
}

// parseOpenRange 解析单个 "bytes=start-" / "bytes=start-end"（不需要总长）。
func parseOpenRange(header string) (start, end int64, ok bool) {
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(strings.ToLower(header), "bytes=") {
		return 0, 0, false
	}
	spec := strings.TrimSpace(header[len("bytes="):])
	if spec == "" || strings.Contains(spec, ",") {
		return 0, 0, false
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
		return 0, 0, false
	}
	s, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil || s < 0 {
		return 0, 0, false
	}
	if strings.TrimSpace(parts[1]) == "" {
		return s, -1, true
	}
	e, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil || e < s {
		return 0, 0, false
	}
	return s, e, true
}

// stallAwareBody 在 stall 看门狗取消时关闭上游 body，并把读错误归一成 errUpstreamStall。
type stallAwareBody struct {
	ctx  context.Context
	body io.ReadCloser
}

func (s *stallAwareBody) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, errUpstreamStall
	}
	n, err := s.body.Read(p)
	if err != nil {
		if s.ctx.Err() != nil {
			return n, errUpstreamStall
		}
		return n, err
	}
	return n, nil
}

// copyStreamToClientAndFile 把上游字节同时写进半成品与客户端。
// base 是本轮开始时文件里的字节数：客户端只收 [spanStart, spanEnd] 区间，
// 其余字节只落盘（例如客户端从 30GB 处续传，前面的洞仍然要补齐缓存）。
func (e *Engine) copyStreamToClientAndFile(
	ctx context.Context,
	w http.ResponseWriter,
	f *os.File,
	src io.Reader,
	pl *ratelimit.PlatformLimiter,
	prefetch bool,
	idle float64,
	lastProgress *atomic.Int64,
	hasher hash.Hash,
	base, spanStart, spanEnd int64,
) (int64, error) {
	buf := make([]byte, 32*1024)
	var written int64
	var sinceFlush int64
	flusher, canFlush := w.(http.Flusher)

	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			if lastProgress != nil {
				lastProgress.Store(time.Now().UnixNano())
			}
			if hasher != nil {
				_, _ = hasher.Write(buf[:n])
			}
			// 先落盘再发客户端：客户端中途断开时已下载的字节依然有效
			if _, err := f.Write(buf[:n]); err != nil {
				return written, err
			}
			off := base + written
			written += int64(n)

			if spanEnd < 0 || spanStart <= off+int64(n)-1 {
				lo := spanStart - off
				if lo < 0 {
					lo = 0
				}
				hi := int64(n) - 1
				if spanEnd >= 0 && spanEnd-off < hi {
					hi = spanEnd - off
				}
				if lo <= hi {
					if _, err := w.Write(buf[lo : hi+1]); err != nil {
						// 客户端断开是终态：继续向上游续传只会白下载
						return written, fmt.Errorf("%w: %v", errClientGone, err)
					}
					sinceFlush += hi - lo + 1
					if canFlush && sinceFlush >= streamFlushEvery {
						flusher.Flush()
						sinceFlush = 0
					}
				}
			}
			if e.traffic != nil {
				e.traffic.AddDownload(int64(n))
			}
			if prefetch {
				for {
					if !pl.PrefetchPaused() {
						break
					}
					select {
					case <-ctx.Done():
						return written, ctx.Err()
					case <-time.After(200 * time.Millisecond):
					}
				}
				if err := pl.WaitPrefetch(ctx, n, idle); err != nil {
					return written, err
				}
			} else if err := pl.WaitNClass(ctx, n, ratelimit.ClassInteractive); err != nil {
				return written, err
			}
		}
		if readErr == io.EOF {
			flushWriter(w)
			return written, nil
		}
		if readErr != nil {
			// 请求 ctx 被 stall watchdog 取消时，表现为 context.Canceled
			if errors.Is(readErr, context.Canceled) && ctx.Err() == nil {
				return written, errUpstreamStall
			}
			if ctx.Err() == nil && (errors.Is(readErr, context.Canceled) || errors.Is(readErr, context.DeadlineExceeded)) {
				return written, errUpstreamStall
			}
			return written, readErr
		}
	}
}

func flushWriter(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// abortHTTPBody 已写 CL 后无法再发 502：尽量掐断连接，避免客户端无限等剩余字节。
func abortHTTPBody(w http.ResponseWriter) {
	// 响应写出链路可能被 CountWriter/writeTrack 等包装过，
	// ResponseController 会沿 Unwrap() 找到真正支持 Hijack 的底层 writer。
	if conn, _, err := http.NewResponseController(w).Hijack(); err == nil && conn != nil {
		_ = conn.Close()
	}
}
