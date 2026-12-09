package downloader

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMutableSourceSkipsDigestTable(t *testing.T) {
	resetDigestState(t)
	payload := []byte("hf main config v1")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	const url = "https://hf.example/bert/resolve/main/config.json"
	sum := strings.Repeat("ab", 32)
	// 可变来源：校验期内可以使用期望值，但不能按 URL 记住
	if _, err := verifyAndRemember(path, Options{URL: url, ExpectedSHA256: sum, MutableSource: true}); err == nil {
		t.Fatal("mismatched digest accepted")
	}
	// 真实摘要：校验通过且不写摘要表
	_ = os.WriteFile(path, payload, 0o600)
	want := fileSHA256HexForTest(t, path)
	if _, err := verifyAndRemember(path, Options{URL: url, ExpectedSHA256: want, MutableSource: true}); err != nil {
		t.Fatalf("verify = %v", err)
	}
	if d := LookupDigest(url); d != "" {
		t.Fatalf("mutable source remembered: %q", d)
	}
	// 可变来源也不应该从摘要表取历史值当期望
	rememberDigestValue(url, want)
	opt := Options{URL: url, MutableSource: true}
	opt.resolveExpectedDigest()
	if opt.ExpectedSHA256 != "" {
		t.Fatalf("mutable source reused stale digest: %q", opt.ExpectedSHA256)
	}
	// 不可变 URL 仍照常记忆
	imm := "https://mirror.example/a/1.0/a-1.0.whl"
	if _, err := verifyAndRemember(path, Options{URL: imm, ExpectedSHA256: want}); err != nil {
		t.Fatalf("immutable verify = %v", err)
	}
	if d := LookupDigest(imm); d != want {
		t.Fatalf("immutable digest not remembered: %q", d)
	}
}

func fileSHA256HexForTest(t *testing.T, path string) string {
	t.Helper()
	sum, err := fileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}
