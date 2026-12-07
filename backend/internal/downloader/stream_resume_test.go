package downloader

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

// rangeUpstream 模拟支持 Range 的上游，并记录收到的 Range 头与真正发出的字节数。
type rangeUpstream struct {
	payload []byte
	etag    string

	mu       sync.Mutex
	ranges   []string
	served   int64
	curStart int64
}

func (u *rangeUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	h := make(http.Header)
	h.Set("ETag", u.etag)
	total := int64(len(u.payload))
	if r.Method == http.MethodHead {
		h.Set("Content-Length", strconv.FormatInt(total, 10))
		return &http.Response{
			StatusCode: http.StatusOK, Header: h,
			Body: io.NopCloser(bytes.NewReader(nil)), ContentLength: total, Request: r,
		}, nil
	}
	u.mu.Lock()
	u.ranges = append(u.ranges, r.Header.Get("Range"))
	u.mu.Unlock()

	start, end := int64(0), total-1
	status := http.StatusOK
	if rh := r.Header.Get("Range"); strings.HasPrefix(rh, "bytes=") {
		spec := strings.TrimPrefix(rh, "bytes=")
		parts := strings.SplitN(spec, "-", 2)
		s, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		if err != nil || s >= total {
			h.Set("Content-Range", fmt.Sprintf("bytes */%d", total))
			return &http.Response{StatusCode: http.StatusRequestedRangeNotSatisfiable, Header: h, Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
		}
		start = s
		end = total - 1
		if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
			e, perr := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
			if perr != nil {
				return nil, fmt.Errorf("bad range")
			}
			if e < total {
				end = e
			}
		}
		if end < start {
			return nil, fmt.Errorf("bad range order")
		}
		status = http.StatusPartialContent
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	}
	body := &countingBody{data: u.payload[start : end+1], u: u}
	return &http.Response{
		StatusCode: status, Header: h, Body: io.NopCloser(body),
		ContentLength: end - start + 1, Request: r,
	}, nil
}

type countingBody struct {
	data []byte
	off  int
	u    *rangeUpstream
}

func (b *countingBody) Read(p []byte) (int, error) {
	if b.off >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.off:])
	b.off += n
	b.u.mu.Lock()
	b.u.served += int64(n)
	b.u.mu.Unlock()
	return n, nil
}

func (u *rangeUpstream) requestedRanges() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]string, len(u.ranges))
	copy(out, u.ranges)
	return out
}

func (u *rangeUpstream) servedBytes() int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.served
}

// dropWriter 模拟客户端在收到 limit 字节后断开。
type dropWriter struct {
	*httptest.ResponseRecorder
	limit   int64
	n       int64
	dropped bool
}

func (w *dropWriter) Write(p []byte) (int, error) {
	if w.dropped || w.n+int64(len(p)) > w.limit {
		w.dropped = true
		return 0, errors.New("client gone")
	}
	n, err := w.ResponseRecorder.Write(p)
	w.n += int64(n)
	return n, err
}

// 交互式下载此前每次请求都从 0 重下：客户端一断，已下载的字节全被删掉。
// 现在必须把进度留在盘上，下一个请求用 Range 从断点继续，且续传后的摘要仍然正确。
func TestStreamResumeAcrossRequests(t *testing.T) {
	oldKeep, oldSync := minKeepPartialBytes, partialSyncEvery
	minKeepPartialBytes, partialSyncEvery = int64(64)<<10, int64(1)<<20
	t.Cleanup(func() { minKeepPartialBytes, partialSyncEvery = oldKeep, oldSync })

	payload := bytes.Repeat([]byte("0123456789abcdef"), (2<<20)/16) // 2 MiB
	sum := sha256.Sum256(payload)
	up := &rangeUpstream{payload: payload, etag: `"stable"`}
	engine, manager := newDownloadEngine(t)
	engine.client.Transport = up
	engine.headClient.Transport = up

	url := "https://mirror.test/models/resume.gguf"
	key := cache.KeyFromURL(url)
	opt := Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
		ExpectedSHA256: hex.EncodeToString(sum[:]),
	}

	// 第一次：客户端在 ~1.5MiB 处断开
	cut := int64(1536) << 10
	first := &dropWriter{ResponseRecorder: httptest.NewRecorder(), limit: cut}
	if _, err := engine.ServePackage(t.Context(), first, opt); err == nil {
		t.Fatal("dropped client reported success")
	}
	if _, ok := manager.Get(key, "huggingface"); ok {
		t.Fatal("interrupted stream was committed to cache")
	}
	tmp, metaPath := engine.partialPaths(key)
	if st, err := os.Stat(tmp); err != nil || st.Size() < cut {
		t.Fatalf("partial progress not kept: size=%v err=%v", st, err)
	}
	if _, ok := readPartialMeta(metaPath); !ok {
		t.Fatal("partial meta missing; next request would restart from zero")
	}

	// 第二次：应该带着 Range 从断点继续，并把整份文件补齐
	up.mu.Lock()
	up.ranges = nil
	up.served = 0
	up.mu.Unlock()
	second := httptest.NewRecorder()
	if _, err := engine.ServePackage(t.Context(), second, opt); err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	ranges := up.requestedRanges()
	if len(ranges) != 1 || !strings.HasPrefix(ranges[0], "bytes=") {
		t.Fatalf("resume did not use Range: %v", ranges)
	}
	var start int64
	if _, err := fmt.Sscanf(ranges[0], "bytes=%d-", &start); err != nil || start < cut {
		t.Fatalf("resume started at %d, want >= %d", start, cut)
	}
	if got, want := int64(second.Body.Len()), int64(len(payload)); got != want {
		t.Fatalf("client got %d bytes, want full %d", got, want)
	}
	if int64(second.Body.Len()) > up.servedBytes()+cut+int64(len(payload)) {
		t.Fatalf("unexpected re-download: served=%d", up.servedBytes())
	}
	if !bytes.Equal(second.Body.Bytes(), payload) {
		t.Fatal("resumed body differs from payload")
	}

	entry, ok := manager.Get(key, "huggingface")
	if !ok {
		t.Fatal("resumed download was not committed")
	}
	stored, err := os.ReadFile(entry.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, payload) {
		t.Fatal("cached file is corrupted after resume")
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("partial meta left behind after commit: %v", err)
	}
}

// 客户端拿 Range 探测未命中的文件时，绝不能为了 1KB 把整个大文件拉一遍。
func TestStreamBoundedRangeDoesNotDownloadWholeFile(t *testing.T) {
	payload := bytes.Repeat([]byte("Z"), 4<<20) // 4 MiB
	up := &rangeUpstream{payload: payload, etag: `"v1"`}
	engine, manager := newDownloadEngine(t)
	engine.client.Transport = up
	engine.headClient.Transport = up

	url := "https://mirror.test/models/probe.bin"
	key := cache.KeyFromURL(url)
	rec := httptest.NewRecorder()
	_, err := engine.ServePackage(t.Context(), rec, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
		RangeHeader: "bytes=100-199",
	})
	if err != nil {
		t.Fatalf("range probe failed: %v", err)
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if got := rec.Body.String(); got != strings.Repeat("Z", 100) {
		t.Fatalf("body = %d bytes, want 100", len(got))
	}
	if want := fmt.Sprintf("bytes 100-199/%d", len(payload)); rec.Header().Get("Content-Range") != want {
		t.Fatalf("Content-Range = %q, want %q", rec.Header().Get("Content-Range"), want)
	}
	if up.servedBytes() > 1<<10 {
		t.Fatalf("probe pulled %d bytes from upstream, want ~100", up.servedBytes())
	}
	if _, ok := manager.Get(key, "huggingface"); ok {
		t.Fatal("range passthrough should not populate the cache")
	}
	if ranges := up.requestedRanges(); len(ranges) != 1 || ranges[0] != "bytes=100-199" {
		t.Fatalf("upstream Range = %v", ranges)
	}
}

// 上次已经下完但没来得及入库（进程被杀/Put 失败）时，下次请求应直接校验入库，不再回源。
func TestStreamCommitsFinishedPartialWithoutUpstream(t *testing.T) {
	payload := []byte("complete-file-payload")
	up := &rangeUpstream{payload: payload, etag: `"v1"`}
	engine, manager := newDownloadEngine(t)
	engine.client.Transport = up
	engine.headClient.Transport = up

	url := "https://mirror.test/models/finished.bin"
	key := cache.KeyFromURL(url)
	tmp, metaPath := engine.partialPaths(key)
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	pf := &partialFile{dataPath: tmp, metaPath: metaPath, Size: int64(len(payload))}
	if err := os.WriteFile(metaPath, []byte(fmt.Sprintf(`{"len":%d,"size":%d,"etag":"\"v1\""}`, len(payload), len(payload))), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = pf

	rec := httptest.NewRecorder()
	if _, err := engine.ServePackage(t.Context(), rec, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(payload)),
	}); err != nil {
		t.Fatalf("serve finished partial: %v", err)
	}
	if !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("body = %q", rec.Body.String())
	}
	if got := up.requestedRanges(); len(got) != 0 {
		t.Fatalf("finished partial still hit upstream: %v", got)
	}
	entry, ok := manager.Get(key, "huggingface")
	if !ok {
		t.Fatal("finished partial was not committed")
	}
	if entry.Size != int64(len(payload)) {
		t.Fatalf("entry size = %d", entry.Size)
	}
}

// 客户端带来的 Range 头绝不能透给上游：npm/goproxy 这类跳过 HEAD、总长未知的平台，
// 一旦上游按 Range 回 206，1KB 的片段就会被当成完整文件入库（实测 vue 包被缓存成 1024 字节）。
func TestStreamIgnoresClientRangeHeaderOnMiss(t *testing.T) {
	payload := bytes.Repeat([]byte("Q"), 2<<20)
	up := &rangeUpstream{payload: payload, etag: `"npm"`}
	engine, manager := newDownloadEngine(t)
	engine.client.Transport = up
	engine.headClient.Transport = up

	url := "https://mirror.test/vue/-/vue-3.4.21.tgz"
	key := cache.KeyFromURL(url)
	headers := make(http.Header)
	headers.Set("Range", "bytes=0-1023") // 客户端探测

	// 总长未知 + 区间请求：只透传该区间，不整包回源、不入库
	rec := httptest.NewRecorder()
	if _, err := engine.ServePackage(t.Context(), rec, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "npm", Kind: "package",
		Headers: headers, RangeHeader: "bytes=0-1023",
	}); err != nil {
		t.Fatalf("range probe failed: %v", err)
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if got := rec.Body.Len(); got != 1024 {
		t.Fatalf("probe body = %d bytes, want 1024", got)
	}
	if got := int64(len(payload)); up.servedBytes() > 4096 {
		t.Fatalf("probe pulled %d bytes from %d", up.servedBytes(), got)
	}
	if _, ok := manager.Get(key, "npm"); ok {
		t.Fatal("range passthrough should not populate the cache")
	}
	if ranges := up.requestedRanges(); len(ranges) != 1 || ranges[0] != "bytes=0-1023" {
		t.Fatalf("upstream Range = %v", ranges)
	}

	// 请求头里残留的 Range（未走 RangeHeader 分支）也不能透给上游，否则整包会被截断入库
	up.mu.Lock()
	up.ranges = nil
	up.mu.Unlock()
	rec2 := httptest.NewRecorder()
	if _, err := engine.ServePackage(t.Context(), rec2, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "npm", Kind: "package",
		Headers: headers,
	}); err != nil {
		t.Fatalf("full download failed: %v", err)
	}
	if got := rec2.Body.Len(); got != len(payload) {
		t.Fatalf("client got %d bytes, want full %d", got, len(payload))
	}
	if ranges := up.requestedRanges(); len(ranges) != 1 || ranges[0] != "" {
		t.Fatalf("client Range leaked upstream: %v", ranges)
	}
	entry, ok := manager.Get(key, "npm")
	if !ok {
		t.Fatal("download was not cached")
	}
	if entry.Size != int64(len(payload)) {
		t.Fatalf("cached entry is truncated: %d bytes, want %d", entry.Size, len(payload))
	}
}

// 上游对「没有 Range 的请求」回 206 时，绝不能把片段当成完整文件提交。
func TestStreamRejectsUnexpectedPartialContent(t *testing.T) {
	payload := bytes.Repeat([]byte("W"), 1<<20)
	engine, manager := newDownloadEngine(t)
	engine.client.Transport = integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Content-Range", fmt.Sprintf("bytes 0-1023/%d", len(payload)))
		return &http.Response{
			StatusCode: http.StatusPartialContent, Header: h,
			Body:          io.NopCloser(bytes.NewReader(payload[:1024])),
			ContentLength: 1024, Request: r,
		}, nil
	})

	url := "https://mirror.test/broken/partial.bin"
	key := cache.KeyFromURL(url)
	_, err := engine.ServePackage(t.Context(), httptest.NewRecorder(), Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "npm", Kind: "package",
	})
	if err == nil {
		t.Fatal("unexpected 206 accepted")
	}
	if _, ok := manager.Get(key, "npm"); ok {
		t.Fatal("partial content was committed to cache")
	}
}
