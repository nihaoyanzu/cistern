package cache

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func newBenchManager(b *testing.B) *Manager {
	b.Helper()
	m, err := New(b.TempDir(), 1, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = m.Close() })
	return m
}

func TestConcurrentPutGetDeleteSameKey(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	const workers = 8
	const iterations = 30
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				key := "race:same"
				body := []byte(fmt.Sprintf("worker-%d-iteration-%d", w, i))
				if w%2 == 0 {
					if _, err := m.PutBytes(key, body, "text/plain", 3600, Meta{SourceURL: "https://up.example/a", Kind: "package"}); err != nil {
						t.Errorf("put: %v", err)
					}
				} else {
					// 读/删与写并发：允许 miss，但不能 panic 或返回半截内容
					if _, data, ok := m.ReadAll(key); ok && len(data) == 0 {
						t.Error("read empty body for present entry")
					}
					_, _ = m.Get(key)
					_, f, ok := m.Open(key)
					if ok {
						_ = f.Close()
					}
				}
				if i%5 == 0 {
					_ = m.Delete(key)
				}
			}
		}(w)
	}
	wg.Wait()

	// 收尾：最终写入必须可读
	body := []byte("final")
	if _, err := m.PutBytes("race:same", body, "text/plain", 3600, Meta{SourceURL: "https://up.example/a", Kind: "package"}); err != nil {
		t.Fatal(err)
	}
	_, got, ok := m.ReadAll("race:same")
	if !ok || !bytes.Equal(got, body) {
		t.Fatalf("final read = %q ok=%v", got, ok)
	}
}

func TestConcurrentDistinctPutsAndStats(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	const workers = 12
	const perWorker = 25
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				key := fmt.Sprintf("race:distinct:%d:%d", w, i)
				if _, err := m.PutBytes(key, []byte(key), "text/plain", 3600, Meta{
					SourceURL: "https://up.example/" + key, Kind: "package",
				}); err != nil {
					t.Errorf("put %s: %v", key, err)
				}
			}
		}(w)
	}
	// 并发读取统计/列表，验证索引锁无竞态
	stop := make(chan struct{})
	var reader sync.WaitGroup
	for i := 0; i < 4; i++ {
		reader.Add(1)
		go func() {
			defer reader.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = m.Stats()
					_ = m.List()
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	reader.Wait()

	st := m.Stats()
	if st.Entries < workers*perWorker {
		t.Fatalf("entries = %d, want >= %d", st.Entries, workers*perWorker)
	}
	for w := 0; w < workers; w++ {
		for i := 0; i < perWorker; i++ {
			key := fmt.Sprintf("race:distinct:%d:%d", w, i)
			if _, _, ok := m.ReadAll(key); !ok {
				t.Fatalf("missing %s", key)
			}
		}
	}
}

func TestConcurrentClearAndWrites(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	// 先铺一些数据
	for i := 0; i < 20; i++ {
		key := fmt.Sprintf("clear:seed:%d", i)
		if _, err := m.PutBytes(key, []byte("seed"), "text/plain", 3600, Meta{SourceURL: "https://up.example/s", Kind: "package"}); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	// 清空与写入并发：Clear 期间写入受写租约保护，不得返回错误或脏数据
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			if err := m.Clear(nil); err != nil {
				t.Errorf("clear: %v", err)
			}
		}
		close(stop)
	}()
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				key := fmt.Sprintf("clear:write:%d", w)
				if _, err := m.PutBytes(key, []byte("body"), "text/plain", 3600, Meta{SourceURL: "https://up.example/w", Kind: "package"}); err != nil {
					// Clear 期间的写入被明确拒绝（快速失败），这是预期语义
					if !strings.Contains(err.Error(), "cache clearing") {
						t.Errorf("put during clear: %v", err)
						return
					}
				}
			}
		}(w)
	}
	wg.Wait()
}

func BenchmarkPutBytes64K(b *testing.B) {
	m := newBenchManager(b)
	body := bytes.Repeat([]byte("x"), 64<<10)
	meta := Meta{SourceURL: "https://up.example/bench", Kind: "package"}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		key := fmt.Sprintf("bench:put:%d", i)
		if _, err := m.PutBytes(key, body, "application/octet-stream", 3600, meta); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetCachedEntry(b *testing.B) {
	m := newBenchManager(b)
	body := bytes.Repeat([]byte("y"), 64<<10)
	meta := Meta{SourceURL: "https://up.example/bench", Kind: "package"}
	if _, err := m.PutBytes("bench:get", body, "application/octet-stream", 3600, meta); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := m.Get("bench:get"); !ok {
			b.Fatal("miss")
		}
	}
}

func BenchmarkReadAll256K(b *testing.B) {
	m := newBenchManager(b)
	body := bytes.Repeat([]byte("z"), 256<<10)
	meta := Meta{SourceURL: "https://up.example/bench", Kind: "package"}
	if _, err := m.PutBytes("bench:readall", body, "application/octet-stream", 3600, meta); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, got, ok := m.ReadAll("bench:readall"); !ok || len(got) != len(body) {
			b.Fatal("readall failed")
		}
	}
}

func BenchmarkStats(b *testing.B) {
	m := newBenchManager(b)
	for i := 0; i < 200; i++ {
		key := fmt.Sprintf("bench:stats:%d", i)
		if _, err := m.PutBytes(key, []byte("s"), "text/plain", 3600, Meta{SourceURL: "https://up.example/s", Kind: "package"}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.Stats()
	}
}
