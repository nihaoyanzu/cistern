package cachekey

import (
	"encoding/hex"
	"strings"
	"testing"
)

// 键必须是稳定、定长、可作路径段的十六进制串：算法一变全部缓存失效，
// 长度一变 objectKeySeg 的切分方式就跟着变，所以这里把两个性质钉死。
func TestFromURLStableAndHex(t *testing.T) {
	const u = "https://files.pythonhosted.org/packages/ab/cd/requests-2.31.0-py3-none-any.whl"
	a := FromURL(u)
	b := FromURL(u)
	if a != b {
		t.Fatalf("unstable key: %q vs %q", a, b)
	}
	if len(a) != 32 {
		t.Fatalf("len = %d, want 32 (16 bytes hex)", len(a))
	}
	if _, err := hex.DecodeString(a); err != nil {
		t.Fatalf("not hex: %v", err)
	}
	if strings.ToLower(a) != a {
		t.Fatalf("not lowercase: %q", a)
	}
}

func TestFromURLDistinct(t *testing.T) {
	urls := []string{
		"https://example.com/a",
		"https://example.com/b",
		"https://example.com/a?x=1",
		"http://example.com/a",
		"",
	}
	seen := map[string]string{}
	for _, u := range urls {
		k := FromURL(u)
		if prev, dup := seen[k]; dup {
			t.Fatalf("collision: %q and %q both hash to %q", prev, u, k)
		}
		seen[k] = u
	}
}

// 只要输入差一个字节，键就必须不同（避免尾部截断类实现悄悄丢信息）。
func TestFromURLSensitiveToOneByte(t *testing.T) {
	if FromURL("https://example.com/a") == FromURL("https://example.com/b") {
		t.Fatal("single-byte change did not alter key")
	}
}
