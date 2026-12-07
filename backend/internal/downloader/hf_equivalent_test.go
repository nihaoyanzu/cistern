package downloader

import (
	"context"
	"github.com/nihaoyanzu/cistern/internal/cache"
	"os"
	"path/filepath"
	"testing"
)

func TestHFFileIdentityAcrossRevisions(t *testing.T) {
	repoA, revA, fileA, okA := hfFileIdentity("https://hf-mirror.com/richardyoung/Xiaomi-OCR-0-GGUF/resolve/main/Xiaomi-OCR-0-Q8_0.gguf")
	repoB, revB, fileB, okB := hfFileIdentity("https://hf-mirror.com/richardyoung/Xiaomi-OCR-0-GGUF/resolve/a0cb6d2813d1bf778f06d22bb7a78e35bc4287b8/Xiaomi-OCR-0-Q8_0.gguf")
	if !okA || !okB || repoA != repoB || fileA != fileB || revA != "main" || !isCommitRevision(revB) {
		t.Fatalf("unexpected identities: %q %q %q, %q %q %q", repoA, revA, fileA, repoB, revB, fileB)
	}
}

func TestHFCommitRequestReusesMainCache(t *testing.T) {
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	src := filepath.Join(t.TempDir(), "file.gguf")
	if err := os.WriteFile(src, []byte("model"), 0600); err != nil {
		t.Fatal(err)
	}
	const commit = "a0cb6d2813d1bf778f06d22bb7a78e35bc4287b8"
	const mainURL = "https://hf-mirror.com/richardyoung/Xiaomi-OCR-0-GGUF/resolve/main/Xiaomi-OCR-0-Q8_0.gguf"
	entry, err := manager.Put("hf:pkg:main", src, "application/octet-stream", 0, cache.Meta{SourceURL: mainURL, Kind: "package", RepoCommit: commit})
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{cache: manager}
	hit, file, ok := engine.OpenEquivalentHF(context.Background(), "https://hf-mirror.com/richardyoung/Xiaomi-OCR-0-GGUF/resolve/"+commit+"/Xiaomi-OCR-0-Q8_0.gguf", nil)
	if !ok {
		t.Fatal("commit URL did not reuse cached main file")
	}
	defer file.Close()
	if hit.Key != entry.Key {
		t.Fatalf("used %s, want %s", hit.Key, entry.Key)
	}
}
