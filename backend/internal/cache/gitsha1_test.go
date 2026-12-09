package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/gitsha1"
)

func TestPutVerifiesGitSHA1Digest(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	data := []byte("hf non-lfs config.json")
	sha := sha256.Sum256(data)
	src := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	blobID, err := gitsha1.File(src)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := m.Put("hf:pkg:demo", src, "application/json", 0, Meta{
		SourceURL: "https://hf.example/bert/resolve/main/config.json",
		Kind:      "package",
		Digest:    "git-sha1:" + blobID,
	})
	if err != nil {
		t.Fatalf("put = %v", err)
	}
	// 入库统一换算成 sha256，命中/扫描都用同一条
	if entry.Digest != hex.EncodeToString(sha[:]) {
		t.Fatalf("stored digest = %q", entry.Digest)
	}

	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Put("hf:pkg:bad", bad, "application/json", 0, Meta{
		SourceURL: "https://hf.example/bert/resolve/main/bad.json",
		Kind:      "package",
		Digest:    "git-sha1:" + blobID,
	}); err == nil {
		t.Fatal("git-sha1 mismatch accepted")
	}
}

func TestPutServesGitBlobETagForClients(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	src := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(src, []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	blobID, err := gitsha1.File(src)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(`{"a":1}`))
	entry, err := m.Put("hf:pkg:etag", src, "application/json", 0, Meta{
		SourceURL:      "https://hf.example/bert/resolve/main/config.json",
		Kind:           "package",
		UpstreamDigest: "git-sha1:" + blobID,
		Digest:         hex.EncodeToString(sum[:]), // 入库摘要仍是 sha256
	})
	if err != nil {
		t.Fatal(err)
	}
	// huggingface_hub 用 ETag 比对 git blob 对象 ID，必须是 40 位 sha1 而不是 sha256
	if want := `"` + blobID + `"`; entry.ETag != want {
		t.Fatalf("etag = %s, want %s", entry.ETag, want)
	}
}
