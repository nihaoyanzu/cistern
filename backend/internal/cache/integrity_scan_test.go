package cache

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// 复现旧版并行下载留下的坏条目：按完整长度预分配，内容只写了一小段。
func makeSparseAndPut(t *testing.T, m *Manager, key string, size int64) string {
	t.Helper()
	src := filepath.Join(m.dir, "tmp_"+safeCacheKey(key)+".part")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte("GGUF"), 1024), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	entry, err := m.Put(key, src, "application/octet-stream", 3600, Meta{
		SourceURL: "https://hf-mirror.com/models/" + key, Kind: "package",
	})
	if err != nil {
		t.Fatal(err)
	}
	return entry.FilePath
}

func TestDetectSparseEntries(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	// 正常条目：真实写满 16MiB，不能被误判
	good := bytes.Repeat([]byte("d"), 16<<20)
	if _, err := m.PutBytes("pkg:good", good, "application/octet-stream", 3600, Meta{
		SourceURL: "https://example.test/good", Kind: "package",
	}); err != nil {
		t.Fatal(err)
	}
	badPath := makeSparseAndPut(t, m, "pkg:hole", 16<<20)

	suspects, err := m.DetectSparseEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(suspects) != 1 {
		t.Fatalf("detected %d suspects, want 1: %+v", len(suspects), suspects)
	}
	s := suspects[0]
	if s.Key != "pkg:hole" {
		t.Fatalf("suspect key = %q, want pkg:hole", s.Key)
	}
	if s.FilePath != badPath {
		t.Fatalf("suspect path = %q, want %q", s.FilePath, badPath)
	}
	if s.Size != 16<<20 || s.Allocated >= s.Size/4 {
		t.Fatalf("suspect size=%d allocated=%d, want size=16MiB and allocated<4MiB", s.Size, s.Allocated)
	}
	// 检测必须是只读的
	if _, err := os.Stat(badPath); err != nil {
		t.Fatalf("detect removed the file: %v", err)
	}
}

func TestPurgeSparseEntriesRemovesOnlyHoles(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	good := bytes.Repeat([]byte("d"), 16<<20)
	if _, err := m.PutBytes("pkg:good", good, "application/octet-stream", 3600, Meta{
		SourceURL: "https://example.test/good", Kind: "package",
	}); err != nil {
		t.Fatal(err)
	}
	badPath := makeSparseAndPut(t, m, "pkg:hole", 16<<20)

	purged, err := m.PurgeSparseEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(purged) != 1 || purged[0].Key != "pkg:hole" {
		t.Fatalf("purged = %+v, want only pkg:hole", purged)
	}
	if _, ok := m.GetRaw("pkg:hole"); ok {
		t.Fatal("hole entry still in meta after purge")
	}
	if _, err := os.Stat(badPath); !os.IsNotExist(err) {
		t.Fatalf("hole file still on disk: %v", err)
	}
	if _, ok := m.Get("pkg:good", "other"); !ok {
		t.Fatal("healthy entry was removed")
	}
	if suspected, _ := m.DetectSparseEntries(); len(suspected) != 0 {
		t.Fatalf("suspects remain after purge: %+v", suspected)
	}
}

// 小文件不参与检查：避免阈值附近的正常文件被反复删掉重下。
func TestDetectSparseEntriesSkipsSmallFiles(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	makeSparseAndPut(t, m, "pkg:small", 1<<20)
	suspects, err := m.DetectSparseEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(suspects) != 0 {
		t.Fatalf("small file flagged: %+v", suspects)
	}
}
