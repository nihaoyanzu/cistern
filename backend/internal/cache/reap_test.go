package cache

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"go.etcd.io/bbolt"
)

func setEntryCreatedAt(t *testing.T, m *Manager, key string, at time.Time) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	err := m.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		raw := b.Get([]byte(key))
		if raw == nil {
			return fmt.Errorf("entry %q not found", key)
		}
		var e Entry
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		e.CreatedAt = at
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return b.Put([]byte(key), data)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func entryExists(t *testing.T, m *Manager, key string) (Entry, bool) {
	t.Helper()
	var e Entry
	_ = m.db.View(func(tx *bbolt.Tx) error {
		if raw := tx.Bucket(bucketMeta).Get([]byte(key)); raw != nil {
			_ = json.Unmarshal(raw, &e)
		}
		return nil
	})
	return e, e.Key != ""
}

// 宽限窗口内不回收：过期条目要留给「条件请求 → 304 续期」用。
func TestReapExpiredKeepsEntriesWithinGrace(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	key := "pkg:ttl-test"
	if _, err := m.PutBytes(key, []byte("hello"), "text/plain", 60, Meta{SourceURL: "https://example.com/a", Kind: "package"}); err != nil {
		t.Fatal(err)
	}
	// 2 小时前创建 → TTL 60s 早就过期，但还在 24h 宽限窗口内
	setEntryCreatedAt(t, m, key, time.Now().Add(-2*time.Hour))

	n, freed := m.ReapExpired(4 * time.Hour)
	if n != 0 || freed != 0 {
		t.Fatalf("reaped %d entries (%d bytes), want 0 within grace", n, freed)
	}
	e, ok := entryExists(t, m, key)
	if !ok {
		t.Fatal("entry removed inside grace window")
	}
	if _, err := os.Stat(e.FilePath); err != nil {
		t.Fatalf("file removed inside grace window: %v", err)
	}
}

// 超过宽限窗口后回收：meta 与磁盘文件都要清掉，释放字节数要准。
func TestReapExpiredRemovesEntryPastGrace(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	key := "pkg:stale"
	body := []byte("stale-body")
	if _, err := m.PutBytes(key, body, "text/plain", 60, Meta{SourceURL: "https://example.com/s", Kind: "package"}); err != nil {
		t.Fatal(err)
	}
	setEntryCreatedAt(t, m, key, time.Now().Add(-48*time.Hour))
	e, _ := entryExists(t, m, key)

	n, freed := m.ReapExpired(time.Hour)
	if n != 1 {
		t.Fatalf("reaped %d entries, want 1", n)
	}
	if freed != int64(len(body)) {
		t.Fatalf("freed %d bytes, want %d", freed, len(body))
	}
	if _, ok := entryExists(t, m, key); ok {
		t.Fatal("entry still in meta after reap")
	}
	if _, err := os.Stat(e.FilePath); !os.IsNotExist(err) {
		t.Fatalf("file still on disk after reap: %v", err)
	}
}

// 没有 TTL 的条目归容量淘汰管，reaper 不能碰。
func TestReapExpiredSkipsEntriesWithoutTTL(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	key := "pkg:forever"
	if _, err := m.PutBytes(key, []byte("keep"), "text/plain", 0, Meta{SourceURL: "https://example.com/f", Kind: "package"}); err != nil {
		t.Fatal(err)
	}
	setEntryCreatedAt(t, m, key, time.Now().Add(-365*24*time.Hour))

	if n, _ := m.ReapExpired(0); n != 0 {
		t.Fatalf("reaped %d no-TTL entries, want 0", n)
	}
	if _, ok := entryExists(t, m, key); !ok {
		t.Fatal("no-TTL entry was removed")
	}
}

// 在飞写入的条目不能被回收（下载还没提交，删了会让 Put 落空）。
func TestReapExpiredSkipsGuardedWrite(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	key := "pkg:inflight"
	if _, err := m.PutBytes(key, []byte("x"), "text/plain", 60, Meta{SourceURL: "https://example.com/i", Kind: "package"}); err != nil {
		t.Fatal(err)
	}
	setEntryCreatedAt(t, m, key, time.Now().Add(-48*time.Hour))
	m.BeginGuardedWrite(key)
	defer m.EndGuardedWrite(key)

	if n, _ := m.ReapExpired(time.Hour); n != 0 {
		t.Fatalf("reaped %d guarded entries, want 0", n)
	}
	if _, ok := entryExists(t, m, key); !ok {
		t.Fatal("guarded entry was removed")
	}
}

// 仪表盘要能看到「已过期但还占着盘」的量，否则用户看到用了 30GB 却不知道能回收多少。
func TestStatsReportsExpiredBytes(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	if _, err := m.PutBytes("pkg:fresh", []byte("1234"), "text/plain", 3600, Meta{SourceURL: "https://example.com/1", Kind: "package"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PutBytes("pkg:expired", []byte("123456"), "text/plain", 60, Meta{SourceURL: "https://example.com/2", Kind: "package"}); err != nil {
		t.Fatal(err)
	}
	setEntryCreatedAt(t, m, "pkg:expired", time.Now().Add(-2*time.Hour))
	m.mu.Lock()
	m.invalidateStatsLocked()
	m.mu.Unlock()

	st := m.Stats()
	if st.ExpiredSize != 6 {
		t.Fatalf("ExpiredSize = %d, want 6", st.ExpiredSize)
	}
	if st.TotalSize != 10 {
		t.Fatalf("TotalSize = %d, want 10 (expired still counted until reaped)", st.TotalSize)
	}
}

func setEntryAccess(t *testing.T, m *Manager, key string, at time.Time) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	err := m.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		raw := b.Get([]byte(key))
		if raw == nil {
			return fmt.Errorf("entry %q not found", key)
		}
		var e Entry
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		e.LastAccess = at
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return b.Put([]byte(key), data)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 调小配额时按 LRU 淘汰到目标水位，且淘汰过程不能把全局锁一直占着。
func TestEvictKeepsMostRecentlyUsed(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	now := time.Now()
	body := make([]byte, 400_000)
	keys := []string{"pkg:lru-old", "pkg:lru-mid", "pkg:lru-newer", "pkg:lru-newest"}
	paths := map[string]string{}
	for i, k := range keys {
		e, err := m.PutBytes(k, body, "text/plain", 0, Meta{SourceURL: "https://example.com/" + k, Kind: "package"})
		if err != nil {
			t.Fatal(err)
		}
		paths[k] = e.FilePath
		setEntryAccess(t, m, k, now.Add(time.Duration(i)*time.Minute))
	}

	m.SetMaxSizeGB(0.001) // ≈1.07MB，而上面共 1.6MB

	kept := 0
	for i, k := range keys {
		_, ok := entryExists(t, m, k)
		if ok {
			kept++
			if _, err := os.Stat(paths[k]); err != nil {
				t.Fatalf("kept entry %s has no file: %v", k, err)
			}
			continue
		}
		if i > 1 {
			t.Fatalf("recent entry %s was evicted while older ones survive", k)
		}
		if _, err := os.Stat(paths[k]); !os.IsNotExist(err) {
			t.Fatalf("evicted entry %s file still on disk: %v", k, err)
		}
	}
	if kept != 2 {
		t.Fatalf("kept %d entries, want 2", kept)
	}
	if st := m.Stats(); st.TotalSize > st.MaxSize {
		t.Fatalf("TotalSize %d still above MaxSize %d", st.TotalSize, st.MaxSize)
	}
}
