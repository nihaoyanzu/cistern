package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeleteIfCreatedAtKeepsReplacement(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	put := func(data string) *Entry {
		src := filepath.Join(t.TempDir(), "source")
		if err := os.WriteFile(src, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		entry, err := m.Put("same-key", src, "application/octet-stream", 0, Meta{SourceURL: "https://example.test/file.whl", Kind: "package"})
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	old := put("old")
	newEntry := put("new")
	removed, err := m.DeleteIfCreatedAt(old.Key, old.CreatedAt)
	if err != nil || removed {
		t.Fatalf("stale delete removed replacement: removed=%v err=%v", removed, err)
	}
	if _, ok := m.Get(newEntry.Key); !ok {
		t.Fatal("replacement missing")
	}
}

func TestExplicitDeleteRejectsEarlierDownloadCommit(t *testing.T) {
	m, err := New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	epoch := m.BeginGuardedWrite("key")
	defer m.EndGuardedWrite("key")
	if err := m.DeleteRequested("key"); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(src, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Put("key", src, "application/octet-stream", 0, Meta{SourceURL: "https://example.test/file.whl", Kind: "package", DeleteEpoch: epoch, GuardDelete: true}); err == nil {
		t.Fatal("deleted download was recommitted")
	}
	if _, ok := m.Get("key"); ok {
		t.Fatal("deleted entry reappeared")
	}
}

func TestLegacyMavenSnapshotGetsShortTTL(t *testing.T) {
	entry := Entry{Kind: "package", SourceURL: "https://repo.maven.apache.org/maven2/org/demo/1.0-SNAPSHOT/demo-1.0-SNAPSHOT.jar"}
	if got := effectiveEntryTTL(entry); got != 300 {
		t.Fatalf("legacy snapshot TTL = %d", got)
	}
}
