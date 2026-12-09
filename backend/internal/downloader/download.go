package downloader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
	"go.uber.org/zap"
)

// minKeepPartialBytes 低于该进度时失败后不留半成品（续传没有价值）。
// 用变量而非常量：测试需要把阈值调小。
var minKeepPartialBytes = int64(64) << 20

func (e *Engine) download(ctx context.Context, opt Options) (*Result, error) {
	opt.resolveExpectedDigest()
	opt.DeleteEpoch = e.cache.BeginGuardedWrite(opt.CacheKey)
	defer e.cache.EndGuardedWrite(opt.CacheKey)
	ctx, _ = WithHubFileMeta(ctx)
	if opt.Prefetch {
		if err := e.cache.AllowPrefetchWrite(); err != nil {
			return nil, err
		}
	}
	if err := e.cache.HoldWrite(); err != nil {
		return nil, err
	}
	defer e.cache.ReleaseWrite()
	pl := e.limiters.Get(opt.Platform)
	if pl == nil {
		return nil, fmt.Errorf("no rate limiter for platform %s", opt.Platform)
	}
	if err := e.acquireTaskSlot(ctx, pl, opt); err != nil {
		return nil, err
	}
	lease := newPrefetchLease(e, pl, opt)
	defer lease.close()
	notifyAcquired(opt)

	contentRetries := 0
	fallbackURL := integrityFallbackURL(opt)
	usedFallback := false
	for {
		res, err := e.downloadOnce(ctx, pl, opt, lease, contentRetries > 0)
		if err == nil {
			return res, nil
		}
		if ErrorCode(err) == CodeDigestMismatch && fallbackURL != "" && !usedFallback {
			e.wipePartial(opt)
			opt = withIntegrityFallback(opt, fallbackURL)
			usedFallback = true
			contentRetries = 0
			if e.log != nil {
				e.log.Warn("digest mismatch; retrying official file source",
					zap.String("source", opt.metaSource()), zap.String("fallback", fallbackURL), zap.Error(err))
			}
			continue
		}
		c := ClassOf(err)
		if c == ClassContentChanged && contentRetries < 1 {
			contentRetries++
			e.wipePartial(opt)
			if e.log != nil {
				e.log.Warn("content changed; full redownload",
					zap.String("url", opt.URL),
					zap.Error(err),
				)
			}
			continue
		}
		if c == ClassContentChanged {
			e.wipePartial(opt)
		}
		return res, wrapClassified(err, false)
	}
}

func (e *Engine) wipePartial(opt Options) {
	_ = e.cache.ClearChunks(opt.metaSource())
	_ = os.Remove(e.cache.TempPath(opt.CacheKey))
	_ = os.Remove(e.cache.TempPath(opt.CacheKey + ".serial"))
}

func (e *Engine) downloadOnce(ctx context.Context, pl *ratelimit.PlatformLimiter, opt Options, lease *prefetchLease, afterWipe bool) (*Result, error) {
	chunkIdentity := opt.metaSource()
	size := int64(-1)
	ct := opt.ContentType
	if opt.HasKnownSize && !afterWipe {
		size = opt.KnownSize
	} else {
		probe, err := e.headProbe(ctx, opt)
		if err != nil {
			authCan := opt.OnAuthFail != nil
			cl := classifyUpstreamAuth(err, 0, authCan)
			if cl.Class == ClassAuthRetry {
				if refreshErr := e.tryAuthRefresh(ctx, &opt, AuthChallengeOf(err)); refreshErr != nil {
					return nil, fail(CodeAuthFailed, refreshErr.Error(), ClassAuthPermanent, refreshErr)
				}
				probe, err = e.headProbe(ctx, opt)
			}
			if err != nil {
				var upstreamFailure *FailError
				if errors.As(err, &upstreamFailure) && upstreamFailure.Status != 0 && upstreamFailure.Status != http.StatusMethodNotAllowed && upstreamFailure.Status != http.StatusNotImplemented {
					return nil, err
				}
				if ClassOf(err) == ClassCancel {
					return nil, err
				}
				return e.downloadSerial(ctx, pl, opt, lease, ct, "serial")
			}
		}
		size = probe.Size
		if probe.CT != "" {
			ct = probe.CT
		}
		if probe.FinalURL != "" {
			opt.URL = probe.FinalURL
		}
		if probe.ETag != "" {
			opt.IdentityETag = probe.ETag
		}
		opt.LinkedDigest = probe.LinkedDigest
	}
	if size < 0 {
		return e.downloadSerial(ctx, pl, opt, lease, ct, "serial")
	}

	host := hostKey(opt.URL)
	ceiling := opt.Concurrency
	if ceiling <= 0 {
		ceiling = 8
	}

	tmp := e.cache.TempPath(opt.CacheKey)
	resume := false
	if !afterWipe {
		// 过去这里用 st.Size() == size 判断续传，前提是文件被预分配到完整长度。
		// 预分配会让「只写了 295MB 的 38GB 文件」看起来完整，正是坏条目的成因，已移除。
		// 现在残留文件长度 = 已写入的最大偏移，只要非空且不超长就尝试续传，
		// 真正跳过哪些分片完全由 chunks 标记决定（未标记的分片会重下并覆盖）。
		if st, err := os.Stat(tmp); err == nil && st.Size() > 0 && st.Size() <= size {
			resume = true
		} else {
			_ = os.Remove(tmp)
		}
	} else {
		_ = os.Remove(tmp)
	}

	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	// 不预分配：WriteAt 越过 EOF 会自动扩展，失败时文件大小即真实写入量，
	// 既不会伪装成完整文件，也不会在失败后留下一个满长度的空壳。
	if !resume {
		if err := f.Truncate(0); err != nil {
			f.Close()
			return nil, err
		}
	}

	chunkSize := opt.ChunkSize
	if chunkSize <= 0 {
		chunkSize = 5 * 1024 * 1024
	}

	type chunk struct{ start, end int64 }
	var chunks []chunk
	for start := int64(0); start < size; start += chunkSize {
		end := start + chunkSize - 1
		if end >= size {
			end = size - 1
		}
		chunks = append(chunks, chunk{start, end})
	}

	doneSet := map[[2]int64]bool{}
	var already int64
	if resume {
		// 同进程上一次尝试的分片标记可能还在内存缓冲里，先落盘再读，避免误重下
		_ = e.cache.FlushChunkMarks()
		for _, r := range e.cache.GetChunks(chunkIdentity, size, opt.IdentityETag, opt.ChunkTTLHours) {
			for _, ch := range chunks {
				if r == [2]int64{ch.start, ch.end} {
					doneSet[r] = true
					already += r[1] - r[0] + 1
					break
				}
			}
		}
	}
	var downloaded atomic.Int64
	downloaded.Store(already)
	notifyProgress(opt, already, size)
	// 写盘前先确认放得下：38GB 的文件下到 90% 才 ENOSPC 等于白费几个小时
	if err := e.cache.EnsureSpace(size - already); err != nil {
		return nil, fail(CodeDiskFull, err.Error(), ClassHard, err)
	}
	onBytes := func(n int64) {
		if n <= 0 {
			return
		}
		notifyProgress(opt, downloaded.Add(n), size)
	}

	jobs := make(chan chunk, len(chunks))
	for _, ch := range chunks {
		if doneSet[[2]int64{ch.start, ch.end}] {
			continue
		}
		jobs <- ch
	}
	close(jobs)

	var (
		mu                sync.Mutex
		authUsed          bool
		fileErr           error
		active            int
		wake              = make(chan struct{}, 1)
		wg                sync.WaitGroup
		jobCtx, jobCancel = context.WithCancel(ctx)
	)
	defer jobCancel()

	signalWake := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	setErr := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		if fileErr == nil {
			fileErr = err
			jobCancel()
		}
		mu.Unlock()
		signalWake()
	}

	tryAuth := func(challenge http.Header) error {
		mu.Lock()
		if authUsed || opt.OnAuthFail == nil {
			mu.Unlock()
			return fail(CodeAuthFailed, "auth refresh unavailable", ClassAuthPermanent, errUpstreamAuth)
		}
		authUsed = true
		mu.Unlock()
		return e.tryAuthRefresh(jobCtx, &opt, challenge)
	}

	runChunk := func(ch chunk) {
		defer func() {
			mu.Lock()
			active--
			mu.Unlock()
			signalWake()
		}()
		if _, err := e.waitPrefetchGate(jobCtx, pl, opt, lease, nil); err != nil {
			setErr(err)
			return
		}
		if err := pl.AcquireConn(jobCtx, !opt.Prefetch); err != nil {
			setErr(err)
			return
		}
		connHeld := true
		releaseConn := func() {
			if connHeld {
				pl.ReleaseConn()
				connHeld = false
			}
		}
		defer releaseConn()
		ensureConn := func() error {
			if connHeld {
				return nil
			}
			if err := pl.AcquireConn(jobCtx, !opt.Prefetch); err != nil {
				return err
			}
			connHeld = true
			return nil
		}

		cur := ch.start
		var lastErr error
		for attempt := 0; attempt < 5; attempt++ {
			if cur > ch.end {
				break
			}
			mu.Lock()
			fatal := fileErr
			mu.Unlock()
			if fatal != nil || jobCtx.Err() != nil {
				return
			}
			if attempt > 0 {
				if _, err := e.waitPrefetchGate(jobCtx, pl, opt, lease, releaseConn); err != nil {
					setErr(err)
					return
				}
				if err := ensureConn(); err != nil {
					setErr(err)
					return
				}
			}
			mu.Lock()
			canAuth := !authUsed && opt.OnAuthFail != nil
			mu.Unlock()
			var got int64
			err := e.fetchChunk(jobCtx, pl, opt, lease, f, cur, ch.end, size, opt.IdentityETag, canAuth, releaseConn, func(n int64) {
				got += n
				onBytes(n)
			})
			if err == nil {
				_ = e.cache.MarkChunks(chunkIdentity, size, opt.IdentityETag, [][2]int64{{ch.start, ch.end}})
				e.gov.ObserveSuccess(host)
				return
			}
			cur += got
			lastErr = err
			cl := ClassOf(err)
			switch cl {
			case ClassCancel:
				setErr(err)
				return
			case ClassHard, ClassAuthPermanent:
				setErr(wrapClassified(err, false))
				return
			case ClassContentChanged:
				setErr(wrapClassified(err, false))
				return
			case ClassAuthRetry:
				if refreshErr := tryAuth(AuthChallengeOf(err)); refreshErr != nil {
					setErr(refreshErr)
					return
				}
				time.Sleep(200 * time.Millisecond)
				continue
			case ClassRateLimit:
				e.gov.ObserveRateLimit(host)
				signalWake()
				var fe *FailError
				wait := time.Duration(1<<min(attempt, 3)) * 200 * time.Millisecond
				if errors.As(err, &fe) && fe.Retry > 0 {
					wait = fe.Retry
				}
				time.Sleep(wait)
				continue
			case ClassTransient:
				if errors.Is(err, errUpstreamStall) {
					e.gov.ObserveStall(host)
					signalWake()
				}
				time.Sleep(time.Duration(1<<min(attempt, 3)) * 200 * time.Millisecond)
				continue
			default:
				if errors.Is(err, errPrefetchReconnect) || isTransientNetErr(err) {
					time.Sleep(time.Duration(1<<min(attempt, 3)) * 200 * time.Millisecond)
					continue
				}
				setErr(wrapClassified(err, false))
				return
			}
		}
		if lastErr != nil {
			setErr(wrapClassified(lastErr, false))
		}
	}

	// 调度循环：按 HostGovernor.effective 投放工人，从 1 爬升
	var pending []chunk
	for ch := range jobs {
		pending = append(pending, ch)
	}
	for len(pending) > 0 {
		mu.Lock()
		fatal := fileErr
		act := active
		mu.Unlock()
		if fatal != nil {
			break
		}
		if jobCtx.Err() != nil {
			break
		}
		limit := e.gov.Limit(host, ceiling)
		for act < limit && len(pending) > 0 {
			ch := pending[0]
			pending = pending[1:]
			mu.Lock()
			active++
			act = active
			mu.Unlock()
			wg.Add(1)
			go func(ch chunk) {
				defer wg.Done()
				runChunk(ch)
			}(ch)
		}
		if len(pending) == 0 {
			break
		}
		select {
		case <-jobCtx.Done():
			pending = nil
		case <-wake:
		case <-time.After(200 * time.Millisecond):
		}
	}
	wg.Wait()

	mu.Lock()
	err = fileErr
	mu.Unlock()

	// 并行路径事先按完整长度 Truncate 预分配，因此残缺文件在 stat 上和完整文件一样长。
	// 调度循环在 jobCtx 取消时会直接 break 且不产生分块级错误，若不在这里校验覆盖度，
	// 就会把一个带空洞的文件 PUT 成完整缓存（实测出现 38GB 条目仅约 295MB 真实数据）。
	if err == nil {
		if ctxErr := jobCtx.Err(); ctxErr != nil {
			err = wrapClassified(ctxErr, false)
		} else if got := downloaded.Load(); got != size {
			err = &FailError{
				Code:  CodeStalled,
				Msg:   fmt.Sprintf("incomplete parallel download: %d/%d bytes", got, size),
				Class: ClassTransient,
				Cause: errUpstreamStall,
			}
		}
	}
	// 先落盘再入库：元数据比数据更早持久化会让崩溃后出现「满长但内容空洞」的条目
	if err == nil {
		if syncErr := f.Sync(); syncErr != nil {
			err = syncErr
		}
	}
	_ = f.Close()

	if err == nil {
		// 最后一道防线：按分片乱序 WriteAt，只要有一片没落盘（取消/崩溃/标记超前），
		// 文件长度依然等于总长，只有实际占用块数能暴露缺口。宁可重下也不能入库脏数据。
		if verifyErr := cache.VerifyFileAllocated(tmp, size); verifyErr != nil {
			err = &FailError{
				Code:  CodeStalled,
				Msg:   verifyErr.Error(),
				Class: ClassTransient,
				Cause: errUpstreamStall,
			}
		}
	}

	if err != nil {
		// 失败后别把半成品留在盘上：分片标记只为续传服务，
		// 进度过低（或文件很小）时续传几乎没有价值，直接回收，避免垃圾堆积。
		if got := downloaded.Load(); got < minKeepPartialBytes || got*20 < size {
			e.wipePartial(opt)
		}
		// 并发已降到 1 仍失败：可恢复错误改串行兜底
		c := ClassOf(err)
		if e.gov.Limit(host, ceiling) <= 1 && (c == ClassTransient || c == ClassRateLimit) {
			if e.log != nil {
				e.log.Warn("parallel exhausted at concurrency 1; serial fallback",
					zap.String("url", opt.URL),
					zap.Error(err),
				)
			}
			e.wipePartial(opt)
			return e.downloadSerial(ctx, pl, opt, lease, ct, "serial")
		}
		return nil, err
	}

	notifyProgress(opt, size, size)
	opt.resolveExpectedDigest()
	sum, err := verifyAndRemember(tmp, opt)
	if err != nil {
		return nil, &FailError{Code: CodeDigestMismatch, Msg: err.Error(), Class: ClassContentChanged, Cause: errDigestMismatch}
	}
	digest, digestTrusted := opt.ExpectedSHA256, strings.TrimSpace(opt.ExpectedSHA256) != ""
	if sum != "" {
		// 入库统一用 sha256（blake2b / sha1 / SRI 期望也一样）
		digest, digestTrusted = sum, true
	}

	repoCommit, _, _ := HubFileMetaFrom(ctx).snapshot()
	entry, err := e.cache.Put(opt.CacheKey, tmp, ct, opt.TTLSeconds, cache.Meta{
		SourceURL:      opt.metaSource(),
		Kind:           opt.metaKind(),
		Digest:         digest,
		UpstreamDigest: opt.upstreamDigestForMeta(),
		DigestTrusted:  digestTrusted,
		DeleteEpoch:    opt.DeleteEpoch,
		GuardDelete:    true,
		UpstreamETag:   opt.IdentityETag,
		RepoCommit:     repoCommit,
	})
	if err != nil {
		return nil, err
	}
	_ = e.cache.ClearChunks(chunkIdentity)
	_ = os.Remove(tmp)
	RememberVerifiedFile(entry.FilePath, entry.Digest)
	return &Result{Entry: entry, ContentType: ct, Size: size, FromCache: false, Strategy: "parallel"}, nil
}

func (e *Engine) tryAuthRefresh(ctx context.Context, opt *Options, challenge http.Header) error {
	if opt.OnAuthFail == nil {
		return fail(CodeAuthFailed, "no auth refresh hook", ClassAuthPermanent, errUpstreamAuth)
	}
	if opt.Headers == nil {
		opt.Headers = http.Header{}
	}
	if err := opt.OnAuthFail(ctx, opt.Headers, challenge); err != nil {
		return fail(CodeAuthFailed, err.Error(), ClassAuthPermanent, err)
	}
	return nil
}
