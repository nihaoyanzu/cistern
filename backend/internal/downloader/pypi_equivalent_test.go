package downloader

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func TestOpenEquivalentPyPIReusesVerifiedMirrorFile(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	data := []byte("same wheel from two mirrors")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	src := filepath.Join(t.TempDir(), "wheel.whl")
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Put("old-mirror-key", src, "application/octet-stream", 0, cache.Meta{
		SourceURL: "https://mirrors.aliyun.com/pypi/packages/ab/cd/wheel.whl",
		Kind:      "package", Digest: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{cache: manager}
	hit, file, ok := engine.OpenEquivalentPyPI(digest)
	if !ok || hit.Key != entry.Key {
		t.Fatalf("cross-source hit = %#v, ok=%v", hit, ok)
	}
	file.Close()
	if err := os.WriteFile(entry.FilePath, []byte("bad! wheel from two mirrors"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, file, ok := engine.OpenEquivalentPyPI(digest); ok {
		file.Close()
		t.Fatal("reused corrupted cache")
	}
	if _, ok := manager.Get(entry.Key); ok {
		t.Fatal("corrupt cache entry was not removed")
	}
}
