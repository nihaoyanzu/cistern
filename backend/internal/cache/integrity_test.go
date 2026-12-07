package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPutRejectsWrongExpectedDigest(t *testing.T) {
	manager, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	src := filepath.Join(t.TempDir(), "artifact.whl")
	if err := os.WriteFile(src, []byte("wrong bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	const key = "pypi:wrong-artifact"
	_, err = manager.Put(key, src, "application/octet-stream", 0, Meta{
		SourceURL: "https://example.org/packages/artifact.whl",
		Kind:      "package",
		Digest:    "5b20f753242bdf7cb0dcd9be91c903e442163817f0c3a2049178ad90252407c2",
	})
	if err == nil {
		t.Fatal("accepted artifact with wrong digest")
	}
	if _, ok := manager.Get(key); ok {
		t.Fatal("cached artifact after digest failure")
	}
}
