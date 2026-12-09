package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/blake2b"
)

func TestPutVerifiesBlake2bDigest(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	data := []byte("content-addressed pypi wheel")
	h, err := blake2b.New256(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = h.Write(data)
	blake := "blake2b:" + hex.EncodeToString(h.Sum(nil))
	sha := sha256.Sum256(data)

	src := filepath.Join(t.TempDir(), "demo.whl")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	entry, err := m.Put("pypi:demo", src, "application/octet-stream", 0, Meta{
		SourceURL: "http://mirror/pypi/packages/aa/bb/demo-1.0-py3-none-any.whl",
		Kind:      "package",
		Digest:    blake,
	})
	if err != nil {
		t.Fatalf("put = %v", err)
	}
	// 入库摘要统一成 sha256，扫描/命中都不必再回到 blake2b
	if entry.Digest != hex.EncodeToString(sha[:]) {
		t.Fatalf("stored digest = %q", entry.Digest)
	}

	bad := filepath.Join(t.TempDir(), "bad.whl")
	if err := os.WriteFile(bad, []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Put("pypi:bad", bad, "application/octet-stream", 0, Meta{
		SourceURL: "http://mirror/pypi/packages/aa/bb/bad-1.0-py3-none-any.whl",
		Kind:      "package",
		Digest:    blake,
	}); err == nil {
		t.Fatal("blake2b mismatch accepted")
	}
}
