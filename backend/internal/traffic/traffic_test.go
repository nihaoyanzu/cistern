package traffic

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/store"
)

func newRecorder(t *testing.T) *Recorder {
	t.Helper()
	r := New(nil)
	t.Cleanup(r.Close)
	return r
}

func TestAddAndSnapshotTotals(t *testing.T) {
	r := newRecorder(t)
	r.AddDownload(1000)
	r.AddDownload(24)
	r.AddUpload(7)

	s := r.Snapshot()
	if s.UpstreamTotal != 1024 {
		t.Fatalf("UpstreamTotal = %d, want 1024", s.UpstreamTotal)
	}
	if s.DownstreamTotal != 7 {
		t.Fatalf("DownstreamTotal = %d, want 7", s.DownstreamTotal)
	}
	if s.RecentCapacity != maxAccess {
		t.Fatalf("RecentCapacity = %d, want %d", s.RecentCapacity, maxAccess)
	}
}

// 负数字节必须被忽略：某些包装 writer 会在出错时返回负值，累计量不能被拉负。
func TestAddIgnoresNonPositive(t *testing.T) {
	r := newRecorder(t)
	r.AddDownload(-5)
	r.AddDownload(0)
	r.AddUpload(-1)
	s := r.Snapshot()
	if s.UpstreamTotal != 0 || s.DownstreamTotal != 0 {
		t.Fatalf("totals = %d/%d, want 0/0", s.UpstreamTotal, s.DownstreamTotal)
	}
}

// Snapshot 的 recent 是「新→旧」，UI 靠这个顺序直接渲染，不能反。
func TestRecordAndRecentOrder(t *testing.T) {
	r := newRecorder(t)
	for i := 0; i < 3; i++ {
		r.Record(Access{Path: string(rune('a' + i)), Platform: "pypi"})
	}
	s := r.Snapshot()
	if len(s.Recent) != 3 {
		t.Fatalf("recent len = %d", len(s.Recent))
	}
	if s.Recent[0].Path != "c" || s.Recent[2].Path != "a" {
		t.Fatalf("recent order = %q..%q, want c..a", s.Recent[0].Path, s.Recent[2].Path)
	}
	if s.Recent[0].At.IsZero() {
		t.Fatal("Record did not fill At")
	}
}

// 环形缓冲必须严格截断在 maxAccess，避免长时间运行后内存无上限。
func TestRecordTrimsToCapacity(t *testing.T) {
	r := newRecorder(t)
	for i := 0; i < maxAccess+50; i++ {
		r.Record(Access{Path: "x", Platform: "npm"})
	}
	s := r.Snapshot()
	if len(s.Recent) != maxAccess {
		t.Fatalf("recent len = %d, want %d", len(s.Recent), maxAccess)
	}
	if cap(s.Recent) > maxAccess+50 {
		t.Fatalf("unexpected capacity %d", cap(s.Recent))
	}
}

func TestListAccessPaginationAndFilter(t *testing.T) {
	r := newRecorder(t)
	// 10 条 pypi + 5 条 npm，依次记录（pypi 更旧）
	for i := 0; i < 10; i++ {
		r.Record(Access{Path: "pypi", Platform: "pypi", Cache: "hit"})
	}
	for i := 0; i < 5; i++ {
		r.Record(Access{Path: "npm", Platform: "npm", Cache: "miss"})
	}

	items, total := r.ListAccess(1, 3, "")
	if total != 15 || len(items) != 3 {
		t.Fatalf("page1: items=%d total=%d", len(items), total)
	}
	if items[0].Platform != "npm" {
		t.Fatalf("page1 first = %q, want newest npm", items[0].Platform)
	}

	// 越界页返回空切片而非 nil/panic
	items, total = r.ListAccess(99, 10, "")
	if total != 15 || items == nil || len(items) != 0 {
		t.Fatalf("out of range: items=%v total=%d", items, total)
	}

	// page/pageSize 下界钳制
	items, _ = r.ListAccess(0, 0, "")
	if len(items) != 20 && len(items) != 15 {
		t.Fatalf("clamped page size = %d", len(items))
	}

	items, total = r.ListAccess(1, 100, "PYPI") // 平台过滤大小写不敏感
	if total != 10 || len(items) != 10 {
		t.Fatalf("filter: items=%d total=%d", len(items), total)
	}
	for _, a := range items {
		if a.Platform != "pypi" {
			t.Fatalf("filter leaked platform %q", a.Platform)
		}
	}

	if _, total := r.ListAccess(1, 10, "  "); total != 15 {
		t.Fatalf("blank platform should not filter, total = %d", total)
	}
}

func TestHitMissByPlatform(t *testing.T) {
	r := newRecorder(t)
	r.Record(Access{Platform: "pypi", Cache: "hit"})
	r.Record(Access{Platform: "pypi", Cache: "MISS"})
	r.Record(Access{Platform: "", Cache: "miss"})
	r.Record(Access{Platform: "docker", Cache: "other"})

	hits, misses := r.HitMissByPlatform()
	if hits["pypi"] != 1 {
		t.Fatalf("pypi hits = %d, want 1", hits["pypi"])
	}
	if misses["pypi"] != 1 || misses["other"] != 1 {
		t.Fatalf("misses = %v", misses)
	}
	if hits["docker"] != 0 {
		t.Fatalf("docker should have no hits: %v", hits)
	}

	// 全空时返回 nil，避免 UI 渲染空对象
	empty := newRecorder(t)
	if h, m := empty.HitMissByPlatform(); h != nil || m != nil {
		t.Fatalf("empty recorder hits=%v misses=%v, want nil/nil", h, m)
	}
}

func TestAccessPlatformsSortedUnique(t *testing.T) {
	r := newRecorder(t)
	for _, p := range []string{"npm", "pypi", "npm", ""} {
		r.Record(Access{Platform: p})
	}
	got := r.AccessPlatforms()
	if len(got) != 2 || got[0] != "npm" || got[1] != "pypi" {
		t.Fatalf("AccessPlatforms = %v", got)
	}
}

func TestClientIP(t *testing.T) {
	cases := []struct {
		name   string
		remote string
		hdr    map[string]string
		want   string
	}{
		{"xff-single", "10.0.0.1:80", map[string]string{"X-Forwarded-For": "1.2.3.4"}, "1.2.3.4"},
		{"xff-chain", "10.0.0.1:80", map[string]string{"X-Forwarded-For": " 1.2.3.4 , 5.6.7.8"}, "1.2.3.4"},
		{"xff-blank-falls-back", "10.0.0.1:80", map[string]string{"X-Forwarded-For": " , 5.6.7.8", "X-Real-IP": "9.9.9.9"}, "9.9.9.9"},
		{"real-ip", "10.0.0.1:80", map[string]string{"X-Real-IP": " 9.9.9.9 "}, "9.9.9.9"},
		{"remote-with-port", "10.0.0.1:80", nil, "10.0.0.1"},
		{"remote-without-port", "10.0.0.1", nil, "10.0.0.1"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = c.remote
		for k, v := range c.hdr {
			req.Header.Set(k, v)
		}
		if got := ClientIP(req); got != c.want {
			t.Errorf("%s: ClientIP = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCountWriterCountsAndUnwrap(t *testing.T) {
	r := newRecorder(t)
	rec := httptest.NewRecorder()
	cw := &CountWriter{ResponseWriter: rec, Rec: r}

	n, err := cw.Write([]byte("hello"))
	if err != nil || n != 5 {
		t.Fatalf("write = %d, %v", n, err)
	}
	if cw.N != 5 {
		t.Fatalf("cw.N = %d", cw.N)
	}
	if got := r.Snapshot().DownstreamTotal; got != 5 {
		t.Fatalf("recorder downstream = %d, want 5", got)
	}

	// Unwrap 是 Hijack 能穿透包装的关键：ResponseController 依赖它
	if cw.Unwrap() != rec {
		t.Fatal("Unwrap did not return underlying writer")
	}

	cw.Flush() // 底层是 httptest.ResponseRecorder（实现 Flusher），不应 panic
}

// Hijack 必须能穿过 CountWriter 拿到真实 TCP 连接（下载中断时靠它干净地掐断连接）。
func TestCountWriterHijackThroughResponseController(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &CountWriter{ResponseWriter: w}
		conn, buf, err := http.NewResponseController(cw).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
		_ = buf.Flush()
	}))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	var sb bytes.Buffer
	_, _ = sb.ReadFrom(resp.Body)
	if sb.String() != "ok" {
		t.Fatalf("body = %q", sb.String())
	}
}

// 包装后的 writer 仍应满足 Flusher，否则流式下载会在响应头之后卡住。
func TestCountWriterFlushExposesFlusher(t *testing.T) {
	var gotFlush bool
	base := &flushSpy{header: http.Header{}, flush: func() { gotFlush = true }}
	cw := &CountWriter{ResponseWriter: base}
	_, _ = cw.Write([]byte("x"))
	cw.Flush()
	if !gotFlush {
		t.Fatal("Flush not forwarded")
	}
	var _ http.Flusher = cw
}

type flushSpy struct {
	header http.Header
	flush  func()
}

func (f *flushSpy) Header() http.Header         { return f.header }
func (f *flushSpy) Write(p []byte) (int, error) { return len(p), nil }
func (f *flushSpy) WriteHeader(int)             {}
func (f *flushSpy) Flush()                      { f.flush() }

// 持久化：Close 时落库，新的 Recorder 启动必须读回累计量与近期访问。
func TestPersistenceAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open("", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.GetJSON(t.Context(), persistKey, &persisted{}); err != nil && err != sql.ErrNoRows {
		t.Fatalf("store sanity: %v", err)
	}

	r := New(st)
	r.AddDownload(4096)
	r.AddUpload(512)
	r.Record(Access{Path: "/x", Platform: "pypi", Cache: "hit"})
	r.Close()

	r2 := New(st)
	defer r2.Close()
	s := r2.Snapshot()
	if s.UpstreamTotal != 4096 || s.DownstreamTotal != 512 {
		t.Fatalf("restored totals = %d/%d", s.UpstreamTotal, s.DownstreamTotal)
	}
	if len(s.Recent) != 1 || s.Recent[0].Path != "/x" {
		t.Fatalf("restored recent = %+v", s.Recent)
	}
	// 恢复的记录也参与按平台统计
	if h, _ := r2.HitMissByPlatform(); h["pypi"] != 1 {
		t.Fatalf("restored hits = %v", h)
	}
	if _, err := st.GetJSON(t.Context(), persistKey, &persisted{}); err != nil {
		t.Fatalf("persisted JSON unreadable: %v", err)
	}
}

// 采样窗口：有样本且经过 >0.2s 后必须给出非零窗口与速率。
func TestSnapshotRatesAfterSamples(t *testing.T) {
	r := newRecorder(t)
	r.AddDownload(1 << 20)
	time.Sleep(1500 * time.Millisecond)
	r.AddDownload(1 << 20)

	s := r.SnapshotRates()
	if s.WindowSeconds <= 0 {
		t.Fatalf("window = %v, want > 0", s.WindowSeconds)
	}
	if s.UpstreamBps <= 0 {
		t.Fatalf("upstream bps = %v, want > 0", s.UpstreamBps)
	}
	if s.UpstreamTotal != 2<<20 {
		t.Fatalf("total = %d", s.UpstreamTotal)
	}
}
