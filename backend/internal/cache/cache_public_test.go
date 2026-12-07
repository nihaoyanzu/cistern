package cache

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.etcd.io/bbolt"
)

func newCache(t *testing.T) *Manager {
	t.Helper()
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func putTest(t *testing.T, m *Manager, key string, body []byte, ttl int) *Entry {
	t.Helper()
	e, err := m.PutBytes(key, body, "text/plain", ttl, Meta{
		SourceURL: "https://example.com/" + key,
		Kind:      "package",
	})
	if err != nil {
		t.Fatalf("put %q: %v", key, err)
	}
	return e
}

// rawPut 直接写 meta，用来模拟历史/损坏条目（绕过 Put 的校验）。
func rawPut(t *testing.T, m *Manager, e Entry) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.db.Update(func(tx *bbolt.Tx) error {
		data, err := json.Marshal(&e)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketMeta).Put([]byte(e.Key), data)
	}); err != nil {
		t.Fatal(err)
	}
	m.invalidateStatsLocked()
}

func TestOpenAndReadAll(t *testing.T) {
	m := newCache(t)
	e := putTest(t, m, "pkg:open", []byte("payload"), 3600)

	ent, f, ok := m.Open("pkg:open", "pypi")
	if !ok || ent.Key != e.Key {
		t.Fatalf("open = %+v, %v", ent, ok)
	}
	got := make([]byte, len("payload"))
	if _, err := f.Read(got); err != nil {
		t.Fatalf("read: %v", err)
	}
	_ = f.Close()
	if string(got) != "payload" {
		t.Fatalf("body = %q", got)
	}

	ent, data, ok := m.ReadAll("pkg:open")
	if !ok || string(data) != "payload" || ent.Size != int64(len("payload")) {
		t.Fatalf("readall = %+v %q %v", ent, data, ok)
	}

	if _, _, ok := m.Open("pkg:missing"); ok {
		t.Fatal("missing key opened")
	}
	if _, _, ok := m.ReadAll("pkg:missing"); ok {
		t.Fatal("missing key read")
	}
}

// 文件被外部删除 / 长度与 meta 不一致的条目必须当场作废，否则会回给客户端错误的 Content-Length。
func TestOpenDropsCorruptEntries(t *testing.T) {
	m := newCache(t)

	e := putTest(t, m, "pkg:gone", []byte("x"), 3600)
	if err := os.Remove(e.FilePath); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.Open("pkg:gone"); ok {
		t.Fatal("entry with missing file opened")
	}
	if _, ok := m.GetRaw("pkg:gone"); ok {
		t.Fatal("corrupt entry not deleted from meta")
	}

	e = putTest(t, m, "pkg:short", []byte("123456"), 3600)
	if err := os.WriteFile(e.FilePath, []byte("12"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.Open("pkg:short"); ok {
		t.Fatal("entry with size mismatch opened")
	}

	// 缺 source_url/kind 的历史条目
	rawPut(t, m, Entry{Key: "pkg:legacy", FilePath: filepath.Join(m.dir, "legacy"), Size: 1})
	if err := os.WriteFile(filepath.Join(m.dir, "legacy"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.Open("pkg:legacy"); ok {
		t.Fatal("legacy entry without metadata opened")
	}
	if _, ok := m.GetRaw("pkg:legacy"); ok {
		t.Fatal("legacy entry not purged")
	}
}

// 过期条目不删文件：留给条件请求 304 续期；只是不再算 HIT。
func TestOpenExpiredKeepsFile(t *testing.T) {
	m := newCache(t)
	e := putTest(t, m, "pkg:exp", []byte("old"), 60)
	setEntryCreatedAt(t, m, "pkg:exp", time.Now().Add(-2*time.Hour))

	if _, _, ok := m.Open("pkg:exp"); ok {
		t.Fatal("expired entry opened as hit")
	}
	if _, err := os.Stat(e.FilePath); err != nil {
		t.Fatalf("expired file removed (should stay for revalidation): %v", err)
	}
	if _, ok := m.GetStale("pkg:exp"); !ok {
		t.Fatal("GetStale lost expired entry")
	}
}

func TestGetStaleAndReadAllStale(t *testing.T) {
	m := newCache(t)
	e := putTest(t, m, "pkg:stale", []byte("v1"), 60)
	setEntryCreatedAt(t, m, "pkg:stale", time.Now().Add(-2*time.Hour))

	if _, ok := m.GetStale("pkg:missing"); ok {
		t.Fatal("missing key stale-hit")
	}

	ent, ok := m.GetStale("pkg:stale")
	if !ok || ent.UpstreamETag != "" && ent.Key != e.Key {
		t.Fatalf("GetStale = %+v %v", ent, ok)
	}
	ent, f, ok := m.OpenStale("pkg:stale")
	if !ok || ent.Key != e.Key {
		t.Fatalf("OpenStale = %+v %v", ent, ok)
	}
	buf := make([]byte, 2)
	if _, err := f.Read(buf); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if string(buf) != "v1" {
		t.Fatalf("stale body = %q", buf)
	}
	if ent, data, ok := m.ReadAllStale("pkg:stale"); !ok || string(data) != "v1" || ent.Key != e.Key {
		t.Fatalf("ReadAllStale = %+v %q %v", ent, data, ok)
	}

	// 文件消失后 stale 也不能再返回
	if err := os.Remove(e.FilePath); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.GetStale("pkg:stale"); ok {
		t.Fatal("stale entry returned after file removed")
	}
	if _, _, ok := m.OpenStale("pkg:stale"); ok {
		t.Fatal("OpenStale returned removed file")
	}
	if _, _, ok := m.ReadAllStale("pkg:stale"); ok {
		t.Fatal("ReadAllStale returned removed file")
	}
}

func TestRenewTTL(t *testing.T) {
	m := newCache(t)
	putTest(t, m, "pkg:renew", []byte("body"), 60)
	setEntryCreatedAt(t, m, "pkg:renew", time.Now().Add(-2*time.Hour))

	if _, _, ok := m.Open("pkg:renew"); ok {
		t.Fatal("precondition: entry should be expired")
	}
	if err := m.RenewTTL("pkg:renew", 3600); err != nil {
		t.Fatalf("renew: %v", err)
	}
	ent, _, ok := m.Open("pkg:renew")
	if !ok {
		t.Fatal("renewed entry still expired")
	}
	if ent.TTLSeconds != 3600 {
		t.Fatalf("ttl = %d", ent.TTLSeconds)
	}
	if err := m.RenewTTL("pkg:missing", 60); err == nil {
		t.Fatal("renew missing key should fail")
	}
}

func TestSetRepoCommit(t *testing.T) {
	m := newCache(t)
	putTest(t, m, "hf:pkg:x", []byte("w"), 3600)

	if err := m.SetRepoCommit("hf:pkg:x", "  "); err == nil {
		t.Fatal("empty commit accepted")
	}
	if err := m.SetRepoCommit("hf:pkg:missing", "abc"); err == nil {
		t.Fatal("missing key accepted")
	}
	if err := m.SetRepoCommit("hf:pkg:x", " commit-1 "); err != nil {
		t.Fatal(err)
	}
	ent, ok := m.GetRaw("hf:pkg:x")
	if !ok || ent.RepoCommit != "commit-1" {
		t.Fatalf("repo commit = %q", ent.RepoCommit)
	}
	// 相同值不重复写（幂等）
	before := ent.LastAccess
	time.Sleep(5 * time.Millisecond)
	if err := m.SetRepoCommit("hf:pkg:x", "commit-1"); err != nil {
		t.Fatal(err)
	}
	ent, _ = m.GetRaw("hf:pkg:x")
	if !ent.LastAccess.Equal(before) {
		t.Fatal("identical commit rewrote metadata")
	}
}

func TestListSortedByLastAccess(t *testing.T) {
	m := newCache(t)
	putTest(t, m, "pkg:a", []byte("a"), 0)
	putTest(t, m, "pkg:b", []byte("b"), 0)
	setEntryAccess(t, m, "pkg:a", time.Now().Add(-time.Hour))
	setEntryAccess(t, m, "pkg:b", time.Now())

	list := m.List()
	if len(list) != 2 {
		t.Fatalf("list = %d", len(list))
	}
	if list[0].Key != "pkg:b" || list[1].Key != "pkg:a" {
		t.Fatalf("order = %q, %q", list[0].Key, list[1].Key)
	}
	if got := len(newCache(t).List()); got != 0 {
		t.Fatalf("empty cache list = %d", got)
	}
}

func TestFindByDigest(t *testing.T) {
	m := newCache(t)
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if _, err := m.PutBytes("pkg:dig", []byte("data"), "text/plain", 0, Meta{
		SourceURL:     "https://example.com/dig",
		Kind:          "package",
		Digest:        digest,
		DigestTrusted: true,
	}); err != nil {
		t.Fatal(err)
	}

	got := m.FindByDigest(digest)
	if len(got) != 1 || got[0].Key != "pkg:dig" {
		t.Fatalf("FindByDigest = %+v", got)
	}
	// 大小写不敏感
	if got := m.FindByDigest("0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF"); len(got) != 1 {
		t.Fatalf("uppercase digest missed: %+v", got)
	}
	if got := m.FindByDigest("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"); len(got) != 0 {
		t.Fatalf("unknown digest returned %+v", got)
	}

	// 删除后索引也要清掉
	if err := m.Delete("pkg:dig"); err != nil {
		t.Fatal(err)
	}
	if got := m.FindByDigest(digest); len(got) != 0 {
		t.Fatalf("digest index leaked after delete: %+v", got)
	}
}

func TestPurgeIncomplete(t *testing.T) {
	m := newCache(t)
	keep := putTest(t, m, "pkg:keep", []byte("k"), 0)

	badFile := filepath.Join(m.dir, "bad.bin")
	if err := os.WriteFile(badFile, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	rawPut(t, m, Entry{Key: "pkg:no-kind", FilePath: badFile, Size: 3, SourceURL: "https://example.com/x"})

	n, err := m.PurgeIncomplete()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("purged = %d, want 1", n)
	}
	if _, ok := m.GetRaw("pkg:no-kind"); ok {
		t.Fatal("incomplete entry still in meta")
	}
	if _, err := os.Stat(badFile); !os.IsNotExist(err) {
		t.Fatalf("incomplete file still on disk: %v", err)
	}
	if _, ok := m.GetRaw(keep.Key); !ok {
		t.Fatal("valid entry purged")
	}
}

func TestPurgeTempFilesRemovesOnlyTmp(t *testing.T) {
	m := newCache(t)
	tmp := filepath.Join(m.dir, "tmp_abc.part")
	obj := filepath.Join(m.dir, "keep.bin")
	for _, p := range []string{tmp, obj} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n, err := m.PurgeTempFiles()
	if err != nil || n != 1 {
		t.Fatalf("purge = %d, %v", n, err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("tmp file survived")
	}
	if _, err := os.Stat(obj); err != nil {
		t.Fatalf("object file removed: %v", err)
	}
}

func TestClearRemovesEverythingAndCallsAbort(t *testing.T) {
	m := newCache(t)
	putTest(t, m, "pkg:a", []byte("a"), 0)
	putTest(t, m, "pkg:b", []byte("b"), 0)

	aborted := false
	if err := m.Clear(func() { aborted = true }); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if !aborted {
		t.Fatal("abortInflight not called")
	}
	if got := len(m.List()); got != 0 {
		t.Fatalf("entries left after clear: %d", got)
	}
	// 清空后仍可继续写入（clearing 标志必须复位）
	putTest(t, m, "pkg:c", []byte("c"), 0)
}

func TestEnsureSpaceGuards(t *testing.T) {
	old := diskFreeFn
	t.Cleanup(func() { diskFreeFn = old })

	m := newCache(t)
	if err := m.EnsureSpace(0); err != nil {
		t.Fatalf("zero need: %v", err)
	}

	diskFreeFn = func(string) (int64, bool) { return 100, true }
	err := m.EnsureSpace(100)
	var se *SpaceError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want SpaceError", err)
	}
	if se.Need != 100 || se.Free != 100 {
		t.Fatalf("SpaceError = %+v", se)
	}
	if msg := se.Error(); msg == "" {
		t.Fatal("empty SpaceError message")
	}

	// 探测失败（如 Windows 老版本）时不应阻断下载
	diskFreeFn = func(string) (int64, bool) { return 0, false }
	if err := m.EnsureSpace(1 << 40); err != nil {
		t.Fatalf("unknown disk free blocked write: %v", err)
	}
	// 余量足够
	diskFreeFn = func(string) (int64, bool) { return 10 << 30, true }
	if err := m.EnsureSpace(1 << 20); err != nil {
		t.Fatal(err)
	}
}

func TestAllowPrefetchWrite(t *testing.T) {
	old := diskFreeFn
	t.Cleanup(func() { diskFreeFn = old })
	diskFreeFn = func(string) (int64, bool) { return 100 << 30, true }

	m := newCache(t)
	if err := m.AllowPrefetchWrite(); err != nil {
		t.Fatalf("healthy cache rejected prefetch: %v", err)
	}

	// 磁盘余量过低（Stats 有 2s 缓存，改盘量后必须主动失效）
	diskFreeFn = func(string) (int64, bool) { return 1 << 20, true }
	m.mu.Lock()
	m.invalidateStatsLocked()
	m.mu.Unlock()
	if err := m.AllowPrefetchWrite(); err == nil {
		t.Fatal("low disk free allowed prefetch")
	}

	// 水位线：写入接近容量上限后必须挡住预取
	diskFreeFn = func(string) (int64, bool) { return 100 << 30, true }
	m.SetMaxSizeGB(0.001)
	if _, err := m.PutBytes("pkg:fill", make([]byte, 1_000_000), "text/plain", 0, Meta{
		SourceURL: "https://example.com/fill", Kind: "package",
	}); err != nil {
		t.Fatalf("fill: %v", err)
	}
	m.mu.Lock()
	m.invalidateStatsLocked()
	m.mu.Unlock()
	if err := m.AllowPrefetchWrite(); err == nil {
		t.Fatal("water-critical cache allowed prefetch")
	}
}

func TestTempPathAndKeyFromURL(t *testing.T) {
	m := newCache(t)
	p := m.TempPath("pkg:weird/../key")
	if !filepath.IsAbs(p) || filepath.Dir(p) != m.dir {
		t.Fatalf("temp path escapes cache dir: %q", p)
	}
	if filepath.Base(p) == "" || filepath.Base(p) == "." {
		t.Fatalf("temp path base invalid: %q", p)
	}
	if KeyFromURL("https://example.com/a") != KeyFromURL("https://example.com/a") {
		t.Fatal("KeyFromURL unstable")
	}
	if KeyFromURL("https://example.com/a") == KeyFromURL("https://example.com/b") {
		t.Fatal("KeyFromURL collided")
	}
}

func TestSanitizePlatformDir(t *testing.T) {
	cases := map[string]string{
		"pypi": "pypi", "PyPI": "pypi", " npm ": "npm", "hug ging": "other",
		"": "other", "../etc": "other", "a/b": "other",
	}
	for in, want := range cases {
		if got := sanitizePlatformDir(in); got != want {
			t.Errorf("sanitizePlatformDir(%q) = %q, want %q", in, got, want)
		}
	}
}

// 整体容量上限：超过上限时必须按 LRU 淘汰（保留刚写入的条目）。
func TestPutTriggersEviction(t *testing.T) {
	m := newCache(t)
	m.SetMaxSizeGB(0.001) // ≈1.07MB
	old := putTest(t, m, "pkg:old", make([]byte, 600_000), 0)
	setEntryAccess(t, m, "pkg:old", time.Now().Add(-time.Hour))

	putTest(t, m, "pkg:new", make([]byte, 600_000), 0)

	if _, ok := m.GetRaw("pkg:old"); ok {
		t.Fatal("oldest entry survived eviction")
	}
	if _, ok := m.GetRaw("pkg:new"); !ok {
		t.Fatal("newest entry was evicted")
	}
	if _, err := os.Stat(old.FilePath); !os.IsNotExist(err) {
		t.Fatalf("evicted file still on disk: %v", err)
	}
	if st := m.Stats(); st.TotalSize > st.MaxSize {
		t.Fatalf("total %d > max %d", st.TotalSize, st.MaxSize)
	}
}
