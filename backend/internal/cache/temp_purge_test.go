package cache

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 运行期只回收足够旧的临时文件：正在写的大文件 mtime 很新，不能被删。
func TestPurgeTempFilesOlderThanKeepsFreshTemp(t *testing.T) {
	dir := t.TempDir()
	m, err := New(dir, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	fresh := filepath.Join(dir, "tmp_fresh.part")
	stale := filepath.Join(dir, "tmp_stale.part")
	for _, p := range []string{fresh, stale} {
		if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	n, err := m.PurgeTempFilesOlderThan(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("purged %d files, want 1", n)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh temp file was removed: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale temp file still exists: %v", err)
	}
}

// 入库用的对象文件不是 tmp_，不能被临时文件回收误删。
func TestPurgeTempFilesIgnoresObjects(t *testing.T) {
	dir := t.TempDir()
	m, err := New(dir, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	obj := filepath.Join(dir, "objects", "pypi", "ab", "abcd")
	if err := os.MkdirAll(filepath.Dir(obj), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(obj, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(obj, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PurgeTempFilesOlderThan(time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(obj); err != nil {
		t.Fatalf("object file was removed: %v", err)
	}
}
