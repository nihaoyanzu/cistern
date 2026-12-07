package cache

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// 并行下载乱序 WriteAt 时，只要有一片没落盘，长度仍等于总长——只有占用块数能暴露。
func TestVerifyFileAllocatedRejectsSparseFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sparse.bin")
	const size = int64(32) << 20

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil { // 模拟旧版预分配 + 只写头部
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("GGUF"), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if err := VerifyFileAllocated(path, size); err == nil {
		t.Fatal("sparse file passed verification")
	}
}

func TestVerifyFileAllocatedAcceptsFullFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "full.bin")
	body := bytes.Repeat([]byte("d"), int(4<<20))
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyFileAllocated(path, int64(len(body))); err != nil {
		t.Fatalf("full file rejected: %v", err)
	}
}

// 长度不符要报错（哪怕内容占满磁盘）。
func TestVerifyFileAllocatedRejectsWrongSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "short.bin")
	if err := os.WriteFile(path, bytes.Repeat([]byte("d"), 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyFileAllocated(path, 2048); err == nil {
		t.Fatal("size mismatch not detected")
	}
}

// 入库前校验不能因为小文件而拒绝它们（阈值以下跳过稀疏检查，只比长度）。
func TestVerifyFileAllocatedSkipsSparseCheckForSmallFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "small.bin")
	if err := os.WriteFile(path, []byte("tiny"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyFileAllocated(path, 4); err != nil {
		t.Fatalf("small file rejected: %v", err)
	}
}
