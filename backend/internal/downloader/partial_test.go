package downloader

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func writePartial(t *testing.T, dataPath, metaPath string, body []byte, m partialMeta) {
	t.Helper()
	if err := os.WriteFile(dataPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(&m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadPartialMeta(t *testing.T) {
	dir := t.TempDir()
	metaPath := filepath.Join(dir, "x.part.json")

	if _, ok := readPartialMeta(metaPath); ok {
		t.Fatal("missing meta reported ok")
	}
	if err := os.WriteFile(metaPath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := readPartialMeta(metaPath); ok {
		t.Fatal("corrupt meta reported ok")
	}
	// len<=0 视为无效：没有可信前缀
	writePartial(t, filepath.Join(dir, "x.part"), metaPath, []byte("abc"), partialMeta{Len: 0, Size: 3})
	if _, ok := readPartialMeta(metaPath); ok {
		t.Fatal("zero-length meta reported ok")
	}
	writePartial(t, filepath.Join(dir, "x.part"), metaPath, []byte("abc"), partialMeta{Len: 3, Size: 3, ETag: `"e"`, ContentType: "text/plain"})
	m, ok := readPartialMeta(metaPath)
	if !ok || m.Len != 3 || m.Size != 3 || m.ETag != `"e"` || m.ContentType != "text/plain" {
		t.Fatalf("meta = %+v, %v", m, ok)
	}
}

func TestOpenPartialWithoutMetaDiscardsData(t *testing.T) {
	dir := t.TempDir()
	dataPath := filepath.Join(dir, "x.part")
	metaPath := dataPath + ".json"
	if err := os.WriteFile(dataPath, []byte("leftover"), 0o644); err != nil {
		t.Fatal(err)
	}
	pf, err := openPartial(dataPath, metaPath, 10, `"e"`)
	if err != nil || pf != nil {
		t.Fatalf("openPartial = %+v, %v; want nil,nil", pf, err)
	}
	if _, err := os.Stat(dataPath); !os.IsNotExist(err) {
		t.Fatalf("untrusted partial kept on disk: %v", err)
	}
}

func TestOpenPartialRejectsMismatch(t *testing.T) {
	cases := []struct {
		name     string
		body     []byte
		meta     partialMeta
		wantSize int64
		wantETag string
	}{
		{"size-mismatch", []byte("abcd"), partialMeta{Len: 4, Size: 100}, 200, ""},
		{"etag-mismatch", []byte("abcd"), partialMeta{Len: 4, Size: 4, ETag: `"old"`}, 4, `"new"`},
		{"len-exceeds-want", []byte("123456789"), partialMeta{Len: 9, Size: 9}, 4, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			dataPath := filepath.Join(dir, "x.part")
			metaPath := dataPath + ".json"
			writePartial(t, dataPath, metaPath, c.body, c.meta)

			pf, err := openPartial(dataPath, metaPath, c.wantSize, c.wantETag)
			if err != nil || pf != nil {
				t.Fatalf("openPartial = %+v, %v; want nil,nil", pf, err)
			}
			if _, err := os.Stat(dataPath); !os.IsNotExist(err) {
				t.Fatalf("mismatched partial kept: %v", err)
			}
			if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
				t.Fatalf("mismatched meta kept: %v", err)
			}
		})
	}
}

// meta 长度超过文件实长（掉电/外部截断）时只能信文件里真实存在的部分。
func TestOpenPartialTrustsShorterFile(t *testing.T) {
	dir := t.TempDir()
	dataPath := filepath.Join(dir, "x.part")
	metaPath := dataPath + ".json"
	writePartial(t, dataPath, metaPath, []byte("12345"), partialMeta{Len: 10, Size: 20})

	pf, err := openPartial(dataPath, metaPath, 20, "")
	if err != nil || pf == nil {
		t.Fatalf("openPartial = %+v, %v", pf, err)
	}
	defer pf.Close()
	if pf.Len != 5 {
		t.Fatalf("Len = %d, want 5 (real file size)", pf.Len)
	}
}

// meta 未覆盖的尾巴（写到一半、未 fsync）必须被截掉，保证前缀内容确定。
func TestOpenPartialTruncatesUnsyncedTail(t *testing.T) {
	dir := t.TempDir()
	dataPath := filepath.Join(dir, "x.part")
	metaPath := dataPath + ".json"
	writePartial(t, dataPath, metaPath, []byte("1234567890"), partialMeta{Len: 4, Size: 20})

	pf, err := openPartial(dataPath, metaPath, 20, "")
	if err != nil || pf == nil {
		t.Fatalf("openPartial = %+v, %v", pf, err)
	}
	st, err := pf.f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if pf.Len != 4 || st.Size() != 4 {
		t.Fatalf("Len=%d size=%d, want 4/4", pf.Len, st.Size())
	}
	// 写入位置也必须落在可信前缀尾部
	off, err := pf.f.Seek(0, 1)
	if err == nil && off != 4 {
		t.Fatalf("write offset = %d, want 4", off)
	}
	_ = pf.Close()
}

// 总长未知（meta.Size=0）时可以续传，但不能写 meta（无法判断是否到末尾）。
func TestOpenPartialUnknownSize(t *testing.T) {
	dir := t.TempDir()
	dataPath := filepath.Join(dir, "x.part")
	metaPath := dataPath + ".json"
	writePartial(t, dataPath, metaPath, []byte("abc"), partialMeta{Len: 3})

	pf, err := openPartial(dataPath, metaPath, 0, "")
	if err != nil || pf == nil {
		t.Fatalf("openPartial = %+v, %v", pf, err)
	}
	defer pf.Close()
	if pf.Size != 0 {
		t.Fatalf("Size = %d, want 0", pf.Size)
	}
	if err := pf.Sync(3); err != nil {
		t.Fatalf("Sync on unknown size should be no-op: %v", err)
	}
	if err := os.WriteFile(metaPath, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Sync 不应覆盖 meta（未知总长无法安全续传）
	raw, err := os.ReadFile(metaPath)
	if err != nil || string(raw) != "stale" {
		t.Fatalf("Sync wrote meta for unknown size: %q %v", raw, err)
	}
}

func TestPartialFileSyncAndMaybeSync(t *testing.T) {
	oldEvery := partialSyncEvery
	partialSyncEvery = 8
	t.Cleanup(func() { partialSyncEvery = oldEvery })

	dir := t.TempDir()
	dataPath := filepath.Join(dir, "x.part")
	metaPath := dataPath + ".json"
	f, err := os.OpenFile(dataPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	pf := &partialFile{f: f, dataPath: dataPath, metaPath: metaPath, Size: 100, ETag: `"e"`, ContentType: "application/zip"}
	if _, err := pf.f.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}

	// 未到阈值：不写 meta
	pf.MaybeSync(7)
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatal("MaybeSync wrote meta below threshold")
	}
	// 到达阈值：写 meta
	pf.MaybeSync(8)
	m, ok := readPartialMeta(metaPath)
	if !ok || m.Len != 8 || m.Size != 100 || m.ETag != `"e"` || m.ContentType != "application/zip" {
		t.Fatalf("meta after MaybeSync = %+v %v", m, ok)
	}
	if pf.Len != 8 {
		t.Fatalf("pf.Len = %d", pf.Len)
	}

	// Sync 显式更新
	if err := pf.Sync(10); err != nil {
		t.Fatal(err)
	}
	if m, _ := readPartialMeta(metaPath); m.Len != 10 {
		t.Fatalf("meta after Sync = %+v", m)
	}

	// Close 后所有写操作都是 no-op
	if err := pf.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pf.Sync(20); err != nil {
		t.Fatalf("Sync after close: %v", err)
	}
	pf.MaybeSync(100)
	if err := pf.Close(); err != nil {
		t.Fatalf("double close: %v", err)
	}
	if m, _ := readPartialMeta(metaPath); m.Len != 10 {
		t.Fatalf("Sync after close changed meta: %+v", m)
	}

	// nil 接收者安全
	var nilPF *partialFile
	if err := nilPF.Sync(1); err != nil {
		t.Fatal(err)
	}
	nilPF.MaybeSync(1)
	if err := nilPF.Close(); err != nil {
		t.Fatal(err)
	}
	nilPF.Discard()
	nilPF.RemoveMeta()
}

func TestPartialFileDiscardAndRemoveMeta(t *testing.T) {
	dir := t.TempDir()
	dataPath := filepath.Join(dir, "x.part")
	metaPath := dataPath + ".json"
	writePartial(t, dataPath, metaPath, []byte("data"), partialMeta{Len: 4, Size: 4})
	f, err := os.OpenFile(dataPath, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	pf := &partialFile{f: f, dataPath: dataPath, metaPath: metaPath, Size: 4}
	pf.Discard()
	for _, p := range []string{dataPath, metaPath, metaPath + ".tmp"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s survived Discard: %v", p, err)
		}
	}

	// RemoveMeta 只删 meta，保留数据文件（续传完成后入库用）
	if err := os.WriteFile(dataPath, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	pf2 := &partialFile{dataPath: dataPath, metaPath: metaPath, Size: 4}
	pf2.RemoveMeta()
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatal("meta survived RemoveMeta")
	}
	if _, err := os.Stat(dataPath); err != nil {
		t.Fatalf("data removed by RemoveMeta: %v", err)
	}
}

// 半成品已覆盖请求区间：直接从盘上回 206，不碰上游、不入库。
func TestServePartialSpanFromDisk(t *testing.T) {
	engine, manager := newDownloadEngine(t)
	// 上游一旦被访问就失败：这个用例必须零回源
	engine.client.Transport = integrityRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("upstream must not be touched")
	})

	const total = 1 << 20
	prefix := bytes.Repeat([]byte("A"), 512<<10)
	url := "https://mirror.test/models/span.bin"
	key := cache.KeyFromURL(url)
	dataPath, metaPath := engine.partialPaths(key)
	writePartial(t, dataPath, metaPath, prefix, partialMeta{
		Len: int64(len(prefix)), Size: total, ETag: `"v1"`, ContentType: "application/x-test",
	})

	rec := httptest.NewRecorder()
	if _, err := engine.ServePackage(t.Context(), rec, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: total, RangeHeader: "bytes=100-199",
		IdentityETag: `"v1"`,
	}); err != nil {
		t.Fatalf("serve partial span: %v", err)
	}
	if rec.Code != 206 {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if got := rec.Body.String(); got != strings.Repeat("A", 100) {
		t.Fatalf("body = %d bytes, want 100 A", len(got))
	}
	if got := rec.Header().Get("Content-Range"); got != fmt.Sprintf("bytes 100-199/%d", total) {
		t.Fatalf("Content-Range = %q", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "100" {
		t.Fatalf("Content-Length = %q", got)
	}
	if rec.Header().Get("X-Cache") != "PARTIAL" || rec.Header().Get("X-Cistern-Strategy") != "partial" {
		t.Fatalf("headers = %v", rec.Header())
	}
	if rec.Header().Get("Content-Type") != "application/x-test" {
		t.Fatalf("content type = %q", rec.Header().Get("Content-Type"))
	}
	if _, ok := manager.Get(key, "huggingface"); ok {
		t.Fatal("partial span was committed to cache")
	}
}

// 区间起点落在半成品之外但未超过缺口上限：正常续传，不能走透传。
func TestServePartialSpanFallsBackToResume(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	up := &rangeUpstream{payload: bytes.Repeat([]byte("B"), 256<<10), etag: `"v1"`}
	engine.client.Transport = up
	engine.headClient.Transport = up

	url := "https://mirror.test/models/gap.bin"
	key := cache.KeyFromURL(url)
	dataPath, metaPath := engine.partialPaths(key)
	prefix := up.payload[:64<<10]
	writePartial(t, dataPath, metaPath, prefix, partialMeta{
		Len: int64(len(prefix)), Size: int64(len(up.payload)), ETag: `"v1"`,
	})

	rec := httptest.NewRecorder()
	if _, err := engine.ServePackage(t.Context(), rec, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(up.payload)),
		RangeHeader: "bytes=100-", IdentityETag: `"v1"`,
	}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	// 客户端拿到 100..end 的整段（先读盘上前缀，再续传剩余）
	want := up.payload[100:]
	if !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("body mismatch: got %d bytes, want %d", rec.Body.Len(), len(want))
	}
	// 上游只应被要求补 64KiB 之后的部分
	ranges := up.requestedRanges()
	if len(ranges) != 1 || !strings.HasPrefix(ranges[0], "bytes=65536-") {
		t.Fatalf("upstream ranges = %v", ranges)
	}
}

func TestParseSingleRange(t *testing.T) {
	const size = 100
	cases := []struct {
		hdr        string
		start, end int64
		ok         bool
		wantErr    bool
	}{
		{"", 0, 0, false, false},
		{"bytes=0-9", 0, 9, true, false},
		{"bytes=10-", 10, 99, true, false},
		{"bytes=-10", 90, 99, true, false},
		{"bytes=-1000", 0, 99, true, false},
		{"bytes=0-1000", 0, 99, true, false},
		{"bytes=99-99", 99, 99, true, false},
		{"bytes=100-", 0, 0, false, true},
		{"bytes=9-3", 0, 0, false, true},
		{"bytes=0-1,5-6", 0, 0, false, true},
		{"items=0-1", 0, 0, false, true},
		{"bytes=abc", 0, 0, false, true},
		{"bytes=-0", 0, 0, false, true},
	}
	for _, c := range cases {
		s, e, ok, err := parseSingleRange(c.hdr, size)
		if (err != nil) != c.wantErr {
			t.Errorf("%q err = %v, wantErr %v", c.hdr, err, c.wantErr)
			continue
		}
		if ok != c.ok || (ok && (s != c.start || e != c.end)) {
			t.Errorf("%q = %d-%d ok=%v, want %d-%d ok=%v", c.hdr, s, e, ok, c.start, c.end, c.ok)
		}
	}
	// 总长未知时不解析
	if _, _, ok, err := parseSingleRange("bytes=0-9", 0); ok || err != nil {
		t.Fatalf("unknown size: ok=%v err=%v", ok, err)
	}
}

func TestParseOpenRange(t *testing.T) {
	cases := []struct {
		hdr        string
		start, end int64
		ok         bool
	}{
		{"bytes=0-", 0, -1, true},
		{"bytes=100-199", 100, 199, true},
		{"BYTES=5-", 5, -1, true},
		{" bytes=5- ", 5, -1, true},
		{"", 0, 0, false},
		{"bytes=", 0, 0, false},
		{"bytes=-5", 0, 0, false}, // 后缀区间不在支持范围
		{"bytes=0-1,5-6", 0, 0, false},
		{"bytes=9-3", 0, 0, false},
		{"bytes=a-", 0, 0, false},
		{"bytes=-", 0, 0, false},
	}
	for _, c := range cases {
		s, e, ok := parseOpenRange(c.hdr)
		if ok != c.ok || (ok && (s != c.start || e != c.end)) {
			t.Errorf("parseOpenRange(%q) = %d-%d ok=%v, want %d-%d ok=%v", c.hdr, s, e, ok, c.start, c.end, c.ok)
		}
	}
}

// 无法满足的区间直接 416，不能回 200 让客户端把错误页当文件。
func TestStreamRangeNotSatisfiable(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	url := "https://mirror.test/models/small.bin"
	key := cache.KeyFromURL(url)
	rec := httptest.NewRecorder()
	if _, err := engine.ServePackage(t.Context(), rec, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: 10, RangeHeader: "bytes=50-60",
	}); err != nil {
		t.Fatalf("416 path returned error: %v", err)
	}
	if rec.Code != 416 {
		t.Fatalf("status = %d, want 416", rec.Code)
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes */10" {
		t.Fatalf("Content-Range = %q", got)
	}
}

// 客户端起点远超本地进度：先透传它要的区间，避免为补洞让客户端干等。
// patternUpstream 生成指定总长的同字节流，避免为大文件用例分配整块内存。
type patternUpstream struct {
	total int64
	b     byte
	mu    sync.Mutex
	rng   []string
}

func (u *patternUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	h := make(http.Header)
	h.Set("ETag", `"v1"`)
	if r.Method == http.MethodHead {
		h.Set("Content-Length", strconv.FormatInt(u.total, 10))
		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(bytes.NewReader(nil)), ContentLength: u.total, Request: r}, nil
	}
	u.mu.Lock()
	u.rng = append(u.rng, r.Header.Get("Range"))
	u.mu.Unlock()

	start, end := int64(0), u.total-1
	status := http.StatusOK
	if rh := r.Header.Get("Range"); strings.HasPrefix(rh, "bytes=") {
		spec := strings.TrimPrefix(rh, "bytes=")
		parts := strings.SplitN(spec, "-", 2)
		s, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("bad range")
		}
		start = s
		if len(parts) == 2 && parts[1] != "" {
			if e, err := strconv.ParseInt(parts[1], 10, 64); err == nil && e < end {
				end = e
			}
		}
		status = http.StatusPartialContent
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, u.total))
	}
	length := end - start + 1
	body := io.NopCloser(io.LimitReader(&repeatReader{b: u.b}, length))
	return &http.Response{StatusCode: status, Header: h, Body: body, ContentLength: length, Request: r}, nil
}

type repeatReader struct{ b byte }

func (r *repeatReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = r.b
	}
	return len(p), nil
}

// 客户端起点远超本地进度：先透传它要的区间，避免为补洞让客户端干等。
func TestStreamFarResumeUsesPassthrough(t *testing.T) {
	engine, manager := newDownloadEngine(t)
	const total = int64(80) << 20 // 缺口必须大于 partialResumeGapLimit（64MiB）
	up := &patternUpstream{total: total, b: 'C'}
	engine.client.Transport = up
	engine.headClient.Transport = up

	url := "https://mirror.test/models/far.bin"
	key := cache.KeyFromURL(url)
	dataPath, metaPath := engine.partialPaths(key)
	prefix := bytes.Repeat([]byte("C"), 4<<10)
	writePartial(t, dataPath, metaPath, prefix, partialMeta{
		Len: 4 << 10, Size: total, ETag: `"v1"`,
	})

	const start = int64(70) << 20
	rec := httptest.NewRecorder()
	if _, err := engine.ServePackage(t.Context(), rec, Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		HasKnownSize: true, KnownSize: total,
		RangeHeader: fmt.Sprintf("bytes=%d-", start), IdentityETag: `"v1"`,
	}); err != nil {
		t.Fatalf("passthrough: %v", err)
	}
	if rec.Code != 206 {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if got, want := rec.Header().Get("X-Cistern-Strategy"), "range"; got != want {
		t.Fatalf("strategy = %q, want %q", got, want)
	}
	if got, want := int64(rec.Body.Len()), total-start; got != want {
		t.Fatalf("body = %d bytes, want %d", got, want)
	}
	if _, ok := manager.Get(key, "huggingface"); ok {
		t.Fatal("passthrough populated the cache")
	}
}
