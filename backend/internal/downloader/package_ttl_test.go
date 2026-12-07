package downloader

import "testing"

func TestSnapshotTTL(t *testing.T) {
	if got := PackageTTL("maven", "https://repo.test/a/1.0-SNAPSHOT/a.jar", 0); got != 300 {
		t.Fatalf("snapshot TTL = %d", got)
	}
	if got := PackageTTL("maven", "https://repo.test/a/1.0/a.jar", 0); got != 0 {
		t.Fatalf("release TTL = %d", got)
	}
}
