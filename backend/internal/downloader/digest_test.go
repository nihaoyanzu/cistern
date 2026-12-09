package downloader

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// resetDigestState 清理全局摘要状态，避免测试间互相污染。
func resetDigestState(t testing.TB) {
	t.Helper()
	digests.Range(func(k, _ any) bool {
		digests.Delete(k)
		return true
	})
	digestSeen.Range(func(k, _ any) bool {
		digestSeen.Delete(k)
		return true
	})
	digestCount.Store(0)
	digestPersistMu.Lock()
	digestPersistPath = ""
	digestDirty = false
	digestSaveSched = false
	digestPersistMu.Unlock()
}

func TestValidStoredDigest(t *testing.T) {
	hex64 := strings.Repeat("a", 64)
	cases := map[string]bool{
		hex64:                   true,
		strings.ToUpper(hex64):  true,
		"sha256-abc":            true,
		"sha512-abc":            true,
		"sha256-":               true,
		strings.Repeat("z", 64): false,
		strings.Repeat("a", 63): false,
		"":                      false,
		"sha1-abc":              false,
	}
	for in, want := range cases {
		if got := validStoredDigest(in); got != want {
			t.Errorf("validStoredDigest(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestNormalizeStoredDigest(t *testing.T) {
	hex64 := strings.Repeat("A", 64)
	if got := normalizeStoredDigest(" " + hex64 + " "); got != strings.ToLower(hex64) {
		t.Fatalf("hex normalize = %q", got)
	}
	if got := normalizeStoredDigest(" sha512-abc "); got != "sha512-abc" {
		t.Fatalf("sri normalize = %q", got)
	}
}

func TestRememberAndLookupDigest(t *testing.T) {
	resetDigestState(t)
	sum := strings.Repeat("b", 64)

	// 非法摘要直接忽略
	RememberDigest("https://x/a", "not-a-digest")
	RememberDigest("https://x/a", "")
	if got := LookupDigest("https://x/a"); got != "" {
		t.Fatalf("invalid digest stored: %q", got)
	}

	RememberDigest("https://x/a#fragment", strings.ToUpper(sum))
	if got := LookupDigest("https://x/a"); got != sum {
		t.Fatalf("lookup = %q", got)
	}
	// 带 fragment / query 的请求也能命中（去 query 索引）
	if got := LookupDigest("https://x/a?token=1"); got != sum {
		t.Fatalf("query lookup = %q", got)
	}
	// 未知 URL
	if got := LookupDigest("https://x/missing"); got != "" {
		t.Fatalf("missing = %q", got)
	}
	// 大小写 hex 也接受（RememberDigest 内部规范化）
	RememberDigest("https://x/b", strings.ToUpper(sum))
	if got := LookupDigest("https://x/b"); got != sum {
		t.Fatalf("upper = %q", got)
	}
}

func TestRememberIntegrity(t *testing.T) {
	resetDigestState(t)
	sum := strings.Repeat("c", 64)
	RememberIntegrity("https://x/sri", "sha512-"+strings.Repeat("Z", 88))
	if got := LookupDigest("https://x/sri"); !strings.HasPrefix(got, "sha512-") {
		t.Fatalf("sri = %q", got)
	}
	RememberIntegrity("https://x/hex", sum)
	if got := LookupDigest("https://x/hex"); got != sum {
		t.Fatalf("hex = %q", got)
	}
	// 空 / 未知算法忽略
	RememberIntegrity("https://x/empty", "")
	RememberIntegrity("https://x/sha1", "sha1-abc")
	if got := LookupDigest("https://x/empty"); got != "" {
		t.Fatalf("empty stored = %q", got)
	}
	if got := LookupDigest("https://x/sha1"); got != "" {
		t.Fatalf("sha1 stored = %q", got)
	}
}

func TestDigestPersistRoundTrip(t *testing.T) {
	resetDigestState(t)
	dir := t.TempDir()
	InitDigestPersist(dir)
	sum := strings.Repeat("d", 64)
	RememberDigest("https://x/persist", sum)
	FlushDigests()

	raw, err := os.ReadFile(filepath.Join(dir, "digests.json"))
	if err != nil {
		t.Fatalf("digests.json: %v", err)
	}
	if !strings.Contains(string(raw), sum) {
		t.Fatalf("digests.json missing digest: %s", raw)
	}

	// 清空内存后重新加载
	digests.Range(func(k, _ any) bool { digests.Delete(k); return true })
	digestCount.Store(0)
	loadDigestsFile()
	if got := LookupDigest("https://x/persist"); got != sum {
		t.Fatalf("reload = %q", got)
	}
}

func TestDigestPersistSkipsInvalidEntries(t *testing.T) {
	resetDigestState(t)
	dir := t.TempDir()
	resetDigestState(t)
	digestPersistMu.Lock()
	digestPersistPath = filepath.Join(dir, "digests.json")
	digestPersistMu.Unlock()

	sum := strings.Repeat("e", 64)
	body := `{"https://x/good":"` + sum + `","":"` + sum + `","https://x/bad":"nope"}`
	if err := os.WriteFile(filepath.Join(dir, "digests.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	loadDigestsFile()
	if got := LookupDigest("https://x/good"); got != sum {
		t.Fatalf("good = %q", got)
	}
	if got := LookupDigest("https://x/bad"); got != "" {
		t.Fatalf("bad entry accepted: %q", got)
	}
	if got := LookupDigest(""); got != "" {
		t.Fatalf("empty key accepted: %q", got)
	}

	// 坏 JSON 不影响已有状态
	digests.Range(func(k, _ any) bool { digests.Delete(k); return true })
	digestCount.Store(0)
	if err := os.WriteFile(filepath.Join(dir, "digests.json"), []byte("{bad json"), 0o600); err != nil {
		t.Fatal(err)
	}
	loadDigestsFile()
	if got := LookupDigest("https://x/good"); got != "" {
		t.Fatalf("corrupt file partially loaded: %q", got)
	}
}

func TestDigestPersistWithoutPath(t *testing.T) {
	resetDigestState(t)
	// 未初始化：Remember 不 panic，flush 直接返回
	RememberDigest("https://x/nopath", strings.Repeat("f", 64))
	FlushDigests()
}

func TestPruneRememberedDigests(t *testing.T) {
	resetDigestState(t)
	// 构造超过上限的条目，验证最旧的被淘汰
	old := maxRememberedDigests
	_ = old
	total := maxRememberedDigests + 5
	for i := 0; i < total; i++ {
		key := "https://x/prune/" + string(rune('a'+i%26)) + "/" + itoaTest(i)
		rememberDigestValue(key, strings.Repeat("a", 64))
		digestSeen.Store(key, time.Now().Add(-time.Duration(total-i)*time.Second).UnixNano())
	}
	pruneRememberedDigests()
	n := 0
	digests.Range(func(_, _ any) bool { n++; return true })
	// 一次削到 80%（留出滞后区间，避免刚削完又被新条目顶到上限反复整表排序）
	want := maxRememberedDigests * 4 / 5
	if n > maxRememberedDigests {
		t.Fatalf("prune left %d entries, want <= %d", n, maxRememberedDigests)
	}
	if n < want-10 || n > want+10 {
		t.Fatalf("prune left %d entries, want about %d", n, want)
	}
	if digestCount.Load() != int64(n) {
		t.Fatalf("digestCount = %d, actual = %d", digestCount.Load(), n)
	}
	// 保留的是最新见过的条目
	if got := LookupDigest("https://x/prune/a/0"); got != "" {
		t.Fatalf("oldest entry survived prune: %q", got)
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestRememberDigestConcurrent(t *testing.T) {
	resetDigestState(t)
	dir := t.TempDir()
	InitDigestPersist(dir)
	defer resetDigestState(t)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sum := sha256.Sum256([]byte(itoaTest(i)))
			for j := 0; j < 50; j++ {
				url := "https://x/concurrent/" + itoaTest(i)
				RememberDigest(url, hex.EncodeToString(sum[:]))
				if got := LookupDigest(url); got == "" {
					t.Errorf("lookup missed for %s", url)
					return
				}
			}
		}(i)
	}
	// 同时进行落盘，验证锁与全局 map 一起工作时无竞态
	done := make(chan struct{})
	go func() {
		for i := 0; i < 5; i++ {
			FlushDigests()
		}
		close(done)
	}()
	wg.Wait()
	<-done
}

func TestVerifyAndRemember(t *testing.T) {
	resetDigestState(t)
	payload := []byte("verify-me")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])
	path := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	opt := Options{URL: "https://x/verify"}
	// 未期望摘要 → 直接通过
	if sum, err := verifyAndRemember(path, opt); err != nil || sum != "" {
		t.Fatalf("no expected digest: sum=%q err=%v", sum, err)
	}
	// hex 匹配
	opt.ExpectedSHA256 = hexSum
	if got, err := verifyAndRemember(path, opt); err != nil || got != hexSum {
		t.Fatalf("hex verify = %q, %v", got, err)
	}
	if got := LookupDigest("https://x/verify"); got != hexSum {
		t.Fatalf("remembered = %q", got)
	}
	// hex 不匹配 → 删除文件并报错
	path2 := filepath.Join(t.TempDir(), "f2.bin")
	if err := os.WriteFile(path2, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	opt.ExpectedSHA256 = strings.Repeat("0", 64)
	if _, err := verifyAndRemember(path2, opt); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("mismatch = %v", err)
	}
	if _, err := os.Stat(path2); !os.IsNotExist(err) {
		t.Fatalf("mismatched file kept: %v", err)
	}
	// 文件不存在 → 报错
	opt.ExpectedSHA256 = hexSum
	if _, err := verifyAndRemember(filepath.Join(t.TempDir(), "nope"), opt); err == nil {
		t.Fatal("missing file verified")
	}
}

func TestFileSHA256(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.bin")
	if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("abc"))
	got, err := fileSHA256(path)
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("fileSHA256 = %q %v", got, err)
	}
	if _, err := fileSHA256(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing file returned digest")
	}
}

func BenchmarkLookupDigest(b *testing.B) {
	sum := strings.Repeat("a", 64)
	RememberDigest("https://bench/pypi/pkg-1.0.whl", sum)
	defer resetDigestState(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if LookupDigest("https://bench/pypi/pkg-1.0.whl") == "" {
			b.Fatal("miss")
		}
	}
}

func BenchmarkRememberDigest(b *testing.B) {
	resetDigestState(b)
	sum := strings.Repeat("a", 64)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		RememberDigest("https://bench/remember", sum)
	}
}
