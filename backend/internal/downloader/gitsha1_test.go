package downloader

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/gitsha1"
)

func TestVerifyAndRememberGitSHA1(t *testing.T) {
	resetDigestState(t)
	payload := []byte("hf-non-lfs-config")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := gitsha1.File(path)
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{URL: "https://hf.example/bert/resolve/main/config.json", ExpectedSHA256: "git-sha1:" + want}
	got, err := verifyAndRemember(path, opt)
	if err != nil {
		t.Fatalf("verify = %v", err)
	}
	sum := sha256.Sum256(payload)
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("returned digest = %s", got)
	}
	// 普通 sha1(内容) 不是 git blob 对象 ID，必须区分开
	if _, err := verifyAndRemember(path, Options{ExpectedSHA256: "sha1:" + want}); err == nil {
		t.Fatal("plain sha1 accepted for git blob id")
	}
	_ = os.WriteFile(path, payload, 0o600)

	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyAndRemember(bad, opt); err == nil {
		t.Fatal("git-sha1 mismatch accepted")
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatalf("mismatched file kept: %v", err)
	}
}

func TestCachedMatchesDigestGitSHA1(t *testing.T) {
	payload := []byte("cached-hf-config")
	path := filepath.Join(t.TempDir(), "cached.json")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := gitsha1.File(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := &cache.Entry{FilePath: path}
	if !CachedMatchesDigest(entry, "git-sha1:"+want) {
		t.Fatal("git-sha1 rejected for matching file")
	}
	if CachedMatchesDigest(entry, "git-sha1:0000000000000000000000000000000000000000") {
		t.Fatal("git-sha1 mismatch accepted")
	}
	// 记忆化：第二次命中不再整文件重算
	before := digestComputeCount.Load()
	if !CachedMatchesDigest(entry, "git-sha1:"+want) {
		t.Fatal("memoised git-sha1 rejected")
	}
	if digestComputeCount.Load() != before {
		t.Fatal("git-sha1 recomputed despite memo")
	}
}
