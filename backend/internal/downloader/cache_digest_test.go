package downloader

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func TestCachedMatchesDigestChecksLegacyEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wheel.whl")
	if err := os.WriteFile(path, []byte("correct"), 0600); err != nil {
		t.Fatal(err)
	}
	entry := &cache.Entry{FilePath: path}
	if CachedMatchesDigest(entry, "5b20f753242bdf7cb0dcd9be91c903e442163817f0c3a2049178ad90252407c2") {
		t.Fatal("accepted wrong cached artifact")
	}
}

func TestCachedMatchesDigestSupportsSHA256AndSRI(t *testing.T) {
	data := []byte("correct")
	path := filepath.Join(t.TempDir(), "package.tgz")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	sha256sum := sha256.Sum256(data)
	sha512sum := sha512.Sum512(data)
	entry := &cache.Entry{FilePath: path, Digest: hex.EncodeToString(sha256sum[:])}
	for _, expected := range []string{
		hex.EncodeToString(sha256sum[:]),
		"sha256-" + base64.StdEncoding.EncodeToString(sha256sum[:]),
		"sha512-" + base64.StdEncoding.EncodeToString(sha512sum[:]),
	} {
		if !CachedMatchesDigest(entry, expected) {
			t.Fatalf("rejected valid digest %q", expected)
		}
	}
}

func TestCachedMatchesKnownDigestUsesStoredReference(t *testing.T) {
	data := []byte("correct")
	path := filepath.Join(t.TempDir(), "file.whl")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	entry := &cache.Entry{FilePath: path, Digest: hex.EncodeToString(sum[:])}
	if !CachedMatchesKnownDigest(entry, "") {
		t.Fatal("stored digest rejected")
	}
	if err := os.WriteFile(path, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if CachedMatchesKnownDigest(entry, "") {
		t.Fatal("corruption accepted after URL hint expired")
	}
}
