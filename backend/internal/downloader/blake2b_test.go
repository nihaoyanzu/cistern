package downloader

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/blake2b"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func TestVerifyAndRememberBlake2b(t *testing.T) {
	resetDigestState(t)
	payload := []byte("pypi-wheel-bytes")
	sum, err := blake2b.New256(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sum.Write(payload)
	want := "blake2b:" + hex.EncodeToString(sum.Sum(nil))
	sha256sum := sha256.Sum256(payload)

	path := filepath.Join(t.TempDir(), "wheel.whl")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	opt := Options{URL: "http://mirror/pypi/packages/aa/bb/x/wheel.whl", ExpectedSHA256: want}
	got, err := verifyAndRemember(path, opt)
	if err != nil {
		t.Fatalf("verify = %v", err)
	}
	// 入库摘要统一换算成 sha256，避免 cache.Put 再读一遍
	if got != hex.EncodeToString(sha256sum[:]) {
		t.Fatalf("returned digest = %s", got)
	}
	// blake2b 由内容寻址路径可随时重算，不写进摘要表（避免挤掉真正需要记住的 sha256）
	if d := LookupDigest(opt.URL); d != "" {
		t.Fatalf("blake2b digest should not be cached, got %q", d)
	}

	bad := filepath.Join(t.TempDir(), "bad.whl")
	if err := os.WriteFile(bad, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyAndRemember(bad, opt); err == nil {
		t.Fatal("blake2b mismatch accepted")
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatalf("mismatched file kept: %v", err)
	}
}

func TestCachedMatchesDigestBlake2b(t *testing.T) {
	payload := []byte("cached-pypi-wheel")
	path := filepath.Join(t.TempDir(), "cached.whl")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := blake2b.New256(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sum.Write(payload)
	want := "blake2b:" + hex.EncodeToString(sum.Sum(nil))
	entry := &cache.Entry{FilePath: path}
	if !CachedMatchesDigest(entry, want) {
		t.Fatal("blake2b digest rejected for matching file")
	}
	if CachedMatchesDigest(entry, "blake2b:"+hex.EncodeToString(make([]byte, 32))) {
		t.Fatal("blake2b mismatch accepted")
	}
}
