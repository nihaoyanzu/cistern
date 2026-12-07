package cache

import (
	"errors"
	"testing"
	"time"

	"go.etcd.io/bbolt"
)

func putTestEntry(t *testing.T, m *Manager, key string, body []byte) {
	t.Helper()
	if _, err := m.PutBytes(key, body, "application/octet-stream", 3600, Meta{
		SourceURL: "https://example.test/" + key, Kind: "package",
	}); err != nil {
		t.Fatal(err)
	}
}

// 分片标记按 URL 前缀隔离：查询 A 不能把 B 的分片算进来，清理 A 也不能动 B。
func TestChunkMarksAreIsolatedPerURL(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	const a = "https://example.test/a.bin"
	const b = "https://example.test/b.bin"
	_ = m.MarkChunks(a, 300, `"etag"`, [][2]int64{{0, 99}})
	_ = m.MarkChunks(b, 300, `"etag"`, [][2]int64{{100, 199}})
	if err := m.FlushChunkMarks(); err != nil {
		t.Fatal(err)
	}

	gotA := m.GetChunks(a, 300, `"etag"`, 24)
	if len(gotA) != 1 || gotA[0] != [2]int64{0, 99} {
		t.Fatalf("A chunks = %v, want [[0 99]]", gotA)
	}
	gotB := m.GetChunks(b, 300, `"etag"`, 24)
	if len(gotB) != 1 || gotB[0] != [2]int64{100, 199} {
		t.Fatalf("B chunks = %v, want [[100 199]]", gotB)
	}

	if err := m.ClearChunks(a); err != nil {
		t.Fatal(err)
	}
	if got := m.GetChunks(a, 300, `"etag"`, 24); len(got) != 0 {
		t.Fatalf("A chunks survived ClearChunks: %v", got)
	}
	if got := m.GetChunks(b, 300, `"etag"`, 24); len(got) != 1 {
		t.Fatalf("B chunks were removed by clearing A: %v", got)
	}
}

// 清理必须同时丢弃内存里尚未落盘的标记，否则它们会在下一次 flush 时写回去。
func TestClearChunksDropsBufferedMarks(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	const u = "https://example.test/c.bin"
	_ = m.MarkChunks(u, 100, `"e"`, [][2]int64{{0, 49}}) // 未达批量阈值，仍在缓冲
	if err := m.ClearChunks(u); err != nil {
		t.Fatal(err)
	}
	if err := m.FlushChunkMarks(); err != nil {
		t.Fatal(err)
	}
	if got := m.GetChunks(u, 100, `"e"`, 24); len(got) != 0 {
		t.Fatalf("buffered marks were flushed after ClearChunks: %v", got)
	}
}

// 攒批：一次 MarkChunks 够 chunkMarkBatch 条时应立即落盘（不依赖定时器）。
func TestMarkChunksFlushesFullBatch(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	const u = "https://example.test/d.bin"
	ranges := make([][2]int64, chunkMarkBatch)
	for i := range ranges {
		ranges[i] = [2]int64{int64(i * 10), int64(i*10 + 9)}
	}
	total := int64(chunkMarkBatch * 10)
	if err := m.MarkChunks(u, total, `"e"`, ranges); err != nil {
		t.Fatal(err)
	}
	if got := m.GetChunks(u, total, `"e"`, 24); len(got) != chunkMarkBatch {
		t.Fatalf("persisted %d marks after a full batch, want %d", len(got), chunkMarkBatch)
	}
}

// 旧格式键（无前缀，无法被前缀查找命中）与过期标记都应在巡检时清掉。
func TestPruneChunkMarksDropsLegacyAndExpired(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	const u = "https://example.test/e.bin"
	if err := m.flushChunkMarks([]ChunkMark{{
		URL: u, TotalSize: 10, ETag: `"e"`, Start: 0, End: 9,
		UpdatedAt: time.Now().Add(-2 * chunkMarkRetain),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := m.db.Update(func(tx *bbolt.Tx) error {
		return tx.Bucket(bucketChunks).Put([]byte("deadbeefdeadbeefdeadbeefdeadbeef"), []byte(`{"url":"legacy"}`))
	}); err != nil {
		t.Fatal(err)
	}

	m.pruneChunkMarks()

	var keys int
	_ = m.db.View(func(tx *bbolt.Tx) error {
		return tx.Bucket(bucketChunks).ForEach(func(k, v []byte) error {
			keys++
			return nil
		})
	})
	if keys != 0 {
		t.Fatalf("%d chunk marks survived prune, want 0", keys)
	}
}

func TestEnsureSpace(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	old := diskFreeFn
	defer func() { diskFreeFn = old }()

	diskFreeFn = func(string) (int64, bool) { return 10 << 30, true }
	if err := m.EnsureSpace(5 << 30); err != nil {
		t.Fatalf("5GiB into 10GiB free should pass: %v", err)
	}
	// 预留 1GiB：9.5GiB 需求放不下
	err = m.EnsureSpace(9500 << 20)
	if err == nil {
		t.Fatal("expected SpaceError when free space is insufficient")
	}
	var se *SpaceError
	if !errors.As(err, &se) {
		t.Fatalf("error type = %T, want *SpaceError", err)
	}
	if se.Free != 10<<30 {
		t.Fatalf("SpaceError.Free = %d, want %d", se.Free, 10<<30)
	}
}

// 新增/删除条目后 /stats 必须立刻反映，不能被 2 秒缓存挡住。
func TestStatsCacheInvalidatedOnMutation(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	putTestEntry(t, m, "pkg:one", make([]byte, 1024))
	if got := m.Stats(); got.Entries != 1 {
		t.Fatalf("entries = %d, want 1", got.Entries)
	}
	putTestEntry(t, m, "pkg:two", make([]byte, 2048))
	if got := m.Stats(); got.Entries != 2 || got.TotalSize != 3072 {
		t.Fatalf("entries=%d total=%d after second put, want 2/3072", got.Entries, got.TotalSize)
	}
	if err := m.Delete("pkg:one"); err != nil {
		t.Fatal(err)
	}
	if got := m.Stats(); got.Entries != 1 || got.TotalSize != 2048 {
		t.Fatalf("entries=%d total=%d after delete, want 1/2048", got.Entries, got.TotalSize)
	}
}
