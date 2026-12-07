package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func TestCompareAndNormalize(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.2.3", "1.2.3", 0},
		{"V1.2.3", " v1.2.3 ", 0},
		{"1.2.4", "1.2.3", 1},
		{"1.2.3", "1.2.4", -1},
		{"2", "1.9.9", 1},
		{"1.10.0", "1.9.0", 1},
		{"1.2", "1.2.0", 0},
		{"1.2.3-rc1", "1.2.3", 0}, // 预发布后缀被忽略
		{"1.2.3+build", "1.2.3", 0},
		{"dev", "0.0.1", -1},
		{"0.0.1", "dev", 1},
		{"dev", "dev", 0},
		{"", "0.0.0", 0},
	}
	for _, c := range cases {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%q,%q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	if normalizeVersion("  v1.0.0  ") != "1.0.0" || normalizeVersion("V2") != "2" || normalizeVersion("") != "" {
		t.Fatal("normalizeVersion wrong")
	}
	if got := splitVer("1.2.3-rc1"); len(got) != 3 || got[2] != 3 {
		t.Fatalf("splitVer = %v", got)
	}
}

func TestParseSHA256Sums(t *testing.T) {
	text := "# comment\n" +
		"\n" +
		"abc123  cistern_linux_amd64\n" +
		"def456 *cistern_linux_arm64\n" +
		"ghi789\tcistern_windows_amd64.tar.gz\n" +
		"brokenline\n"
	if got := parseSHA256Sums(text, "cistern_linux_amd64"); got != "abc123" {
		t.Fatalf("sum = %q", got)
	}
	if got := parseSHA256Sums(text, "cistern_linux_arm64"); got != "def456" {
		t.Fatalf("binary-mode sum = %q", got)
	}
	if got := parseSHA256Sums(text, "cistern_windows_amd64.tar.gz"); got != "ghi789" {
		t.Fatalf("tab sum = %q", got)
	}
	if got := parseSHA256Sums(text, "missing"); got != "" {
		t.Fatalf("missing = %q", got)
	}
	if got := parseSHA256Sums("", "x"); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func TestPickAssets(t *testing.T) {
	want := assetPrefix + runtime.GOOS + "_" + runtime.GOARCH
	assets := []ghAsset{
		{Name: "other"},
		{Name: want, BrowserDownloadURL: "https://x/bin"},
		{Name: "SHA256SUMS"},
	}
	if a := pickAsset(assets); a == nil || a.Name != want || a.BrowserDownloadURL != "https://x/bin" {
		t.Fatalf("pickAsset = %+v", a)
	}
	if a := pickAsset([]ghAsset{{Name: "nope"}}); a != nil {
		t.Fatalf("pickAsset matched %+v", a)
	}
	if a := pickChecksums(assets); a == nil || a.Name != "SHA256SUMS" {
		t.Fatalf("pickChecksums = %+v", a)
	}
	for _, name := range []string{"checksums", "cistern_1.0.0.sha256sums", "SHA256SUMS.txt"} {
		got := pickChecksums([]ghAsset{{Name: name}})
		if name == "SHA256SUMS.txt" {
			if got != nil {
				t.Errorf("pickChecksums(%q) unexpected match", name)
			}
			continue
		}
		if got == nil {
			t.Errorf("pickChecksums(%q) = nil", name)
		}
	}
	if a := pickChecksums(nil); a != nil {
		t.Fatalf("pickChecksums(nil) = %+v", a)
	}
}

func TestPhaseCanCancel(t *testing.T) {
	for _, p := range []string{PhasePreparing, PhaseDownloading, PhaseVerifying} {
		if !phaseCanCancel(p) {
			t.Errorf("phaseCanCancel(%q) = false", p)
		}
	}
	for _, p := range []string{PhaseIdle, PhaseReplacing, PhaseRestarting, PhaseFailed, PhaseCancelled, ""} {
		if phaseCanCancel(p) {
			t.Errorf("phaseCanCancel(%q) = true", p)
		}
	}
}

func TestProgressAndCancel(t *testing.T) {
	c := New(nil, zap.NewNop())
	if p := c.SnapshotProgress(); p.Phase != PhaseIdle {
		t.Fatalf("initial progress = %+v", p)
	}
	c.setProgress(PhaseDownloading, 50, 200, "half", "")
	p := c.SnapshotProgress()
	if p.Phase != PhaseDownloading || p.BytesDone != 50 || p.BytesTotal != 200 || p.Percent != 25 || !p.CanCancel {
		t.Fatalf("progress = %+v", p)
	}
	// 超过 100% 截断
	c.setProgress(PhaseDownloading, 300, 200, "", "")
	if p := c.SnapshotProgress(); p.Percent != 100 {
		t.Fatalf("percent = %v", p.Percent)
	}
	// 未知总量时替换阶段视为 100%
	c.setProgress(PhaseReplacing, 0, 0, "", "")
	if p := c.SnapshotProgress(); p.Percent != 100 || p.CanCancel {
		t.Fatalf("replace progress = %+v", p)
	}
	c.setProgress(PhaseFailed, 0, 0, "", "boom")
	if p := c.SnapshotProgress(); p.Error != "boom" || p.CanCancel {
		t.Fatalf("failed progress = %+v", p)
	}

	// 没有可取消任务
	if err := c.Cancel(); err == nil {
		t.Fatal("cancel without apply succeeded")
	}
	// 替换阶段不可取消
	c.setProgress(PhaseReplacing, 0, 0, "", "")
	if err := c.Cancel(); err == nil || !strings.Contains(err.Error(), "替换") {
		t.Fatalf("cancel during replace = %v", err)
	}

	// 可取消阶段应调用 cancel
	c.setProgress(PhaseDownloading, 1, 2, "", "")
	ctx, cancel := context.WithCancel(context.Background())
	c.cancelMu.Lock()
	c.applyCancel = cancel
	c.cancelMu.Unlock()
	if err := c.Cancel(); err != nil {
		t.Fatalf("cancel = %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("cancel not propagated")
	}
	if p := c.SnapshotProgress(); p.Phase != PhaseCancelled {
		t.Fatalf("phase after cancel = %q", p.Phase)
	}
	// 第二次取消应失败（入口已清空）
	if err := c.Cancel(); err == nil {
		t.Fatal("double cancel succeeded")
	}
}

func TestApplyLocking(t *testing.T) {
	c := New(nil, zap.NewNop())
	if err := c.TryBeginApply(); err != nil {
		t.Fatalf("first lock = %v", err)
	}
	if p := c.SnapshotProgress(); p.Phase != PhasePreparing {
		t.Fatalf("phase = %q", p.Phase)
	}
	if err := c.TryBeginApply(); err == nil {
		t.Fatal("second lock succeeded")
	}
	c.UnlockExclusive()
	if !c.TryLockExclusive() {
		t.Fatal("exclusive lock failed after unlock")
	}
	c.UnlockExclusive()
}

func TestCommitReplace(t *testing.T) {
	c := New(nil, zap.NewNop())
	called := false
	cancel := context.CancelFunc(func() { called = true })
	c.cancelMu.Lock()
	c.applyCancel = cancel
	c.cancelMu.Unlock()

	if err := c.commitReplace(context.Background()); err != nil {
		t.Fatalf("commit = %v", err)
	}
	if called {
		t.Fatal("cancel invoked on commit")
	}
	if c.applyCancel != nil {
		t.Fatal("cancel entry not cleared")
	}

	// 已取消的 ctx 返回错误并清空入口
	c.applyCancel = func() {}
	ctx, cancelCtx := context.WithCancel(context.Background())
	cancelCtx()
	if err := c.commitReplace(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled commit = %v", err)
	}
	if c.applyCancel != nil {
		t.Fatal("cancel entry not cleared after cancelled commit")
	}
}

func TestWrapErrors(t *testing.T) {
	if wrapCancel(nil) != nil {
		t.Fatal("wrapCancel(nil) != nil")
	}
	if !errors.Is(wrapCancel(errDownloadStall), errDownloadStall) {
		t.Fatal("stall lost")
	}
	if !errors.Is(wrapCancel(context.Canceled), context.Canceled) {
		t.Fatal("canceled lost")
	}
	if !errors.Is(wrapCancel(errors.New("http: context canceled")), context.Canceled) {
		t.Fatal("wrapped canceled not normalised")
	}
	other := errors.New("boom")
	if wrapCancel(other) != other {
		t.Fatal("unrelated error modified")
	}

	if wrapPostDeadline(nil) != nil {
		t.Fatal("wrapPostDeadline(nil) != nil")
	}
	if !errors.Is(wrapPostDeadline(context.DeadlineExceeded), context.DeadlineExceeded) && !strings.Contains(wrapPostDeadline(context.DeadlineExceeded).Error(), "超时") {
		t.Fatal("deadline not reported")
	}
	if !errors.Is(wrapPostDeadline(context.Canceled), context.Canceled) {
		t.Fatal("post cancel lost")
	}
	if wrapPostDeadline(other) != other {
		t.Fatal("unrelated post error modified")
	}
}

func TestProgressReader(t *testing.T) {
	var total int64
	r := &progressReader{r: strings.NewReader("abcdef"), onRead: func(n int) { total += int64(n) }}
	buf := make([]byte, 2)
	var got []byte
	for {
		n, err := r.Read(buf)
		got = append(got, buf[:n]...)
		if err != nil {
			break
		}
	}
	if string(got) != "abcdef" || total != 6 {
		t.Fatalf("got=%q total=%d", got, total)
	}
	// 空读不触发回调
	r = &progressReader{r: strings.NewReader(""), onRead: func(int) { t.Fatal("onRead called on eof") }}
	if _, err := r.Read(buf); err == nil {
		t.Fatal("expected EOF")
	}
	// nil 回调安全
	r = &progressReader{r: strings.NewReader("x")}
	if n, err := r.Read(buf); n != 1 || err != nil {
		t.Fatalf("nil callback read = %d %v", n, err)
	}
}

func TestFileSHA256(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte("hello"))
	got, err := fileSHA256(p)
	if err != nil || got != hex.EncodeToString(want[:]) {
		t.Fatalf("fileSHA256 = %q %v", got, err)
	}
	if _, err := fileSHA256(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing file hashed")
	}
}

func TestSyncAndReplace(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "bin")
	newPath := filepath.Join(dir, "bin.new")
	if err := os.WriteFile(dest, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syncFile(newPath); err != nil {
		t.Fatalf("syncFile = %v", err)
	}
	if err := syncFile(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("sync missing file succeeded")
	}
	if err := replaceExecutable(dest, newPath); err != nil {
		t.Fatalf("replaceExecutable = %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "new" {
		t.Fatalf("dest content = %q %v", data, err)
	}
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatal("source still exists after rename")
	}
	// 源不存在时报错
	if err := replaceExecutable(dest, filepath.Join(dir, "nope")); err == nil {
		t.Fatal("replace missing source succeeded")
	}
}

func TestDownloadBytesAndFile(t *testing.T) {
	body := []byte("payload-data")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Length", "12")
			_, _ = w.Write(body)
		case "/err":
			http.Error(w, "nope", http.StatusInternalServerError)
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 100)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(nil, zap.NewNop())
	got, err := c.downloadBytes(context.Background(), srv.URL+"/ok", 1<<20)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("downloadBytes = %q %v", got, err)
	}
	// limit 生效
	got, err = c.downloadBytes(context.Background(), srv.URL+"/big", 8)
	if err != nil || len(got) != 8 {
		t.Fatalf("limited download = %d %v", len(got), err)
	}
	if _, err := c.downloadBytes(context.Background(), srv.URL+"/err", 1<<20); err == nil {
		t.Fatal("HTTP 500 accepted")
	}

	dir := t.TempDir()
	dest := filepath.Join(dir, "asset")
	if err := c.downloadFile(context.Background(), srv.URL+"/ok", dest, int64(len(body))); err != nil {
		t.Fatalf("downloadFile = %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(data, body) {
		t.Fatalf("downloaded = %q %v", data, err)
	}
	if p := c.SnapshotProgress(); p.Phase != PhaseDownloading || p.BytesDone != int64(len(body)) {
		t.Fatalf("progress = %+v", p)
	}
	// 大小不符应报错
	if err := c.downloadFile(context.Background(), srv.URL+"/ok", dest, 999); err == nil {
		t.Fatal("size mismatch accepted")
	}
	if err := c.downloadFile(context.Background(), srv.URL+"/err", dest, 0); err == nil {
		t.Fatal("HTTP error accepted")
	}
}

func TestWatchDownloadStall(t *testing.T) {
	ctx, bump, stalled, stop := watchDownloadStall(context.Background())
	if ctx.Err() != nil {
		t.Fatal("fresh ctx cancelled")
	}
	bump()
	if stalled.Load() {
		t.Fatal("stalled too early")
	}
	stop()
	stop() // 幂等
	if ctx.Err() == nil {
		t.Fatal("stop did not cancel")
	}

	// 父 ctx 取消应结束监视
	parent, cancel := context.WithCancel(context.Background())
	stallCtx, _, _, stop2 := watchDownloadStall(parent)
	cancel()
	stop2()
	if stallCtx.Err() == nil {
		t.Fatal("parent cancel not propagated")
	}
}
