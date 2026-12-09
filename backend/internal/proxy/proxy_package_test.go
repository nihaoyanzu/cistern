package proxy

import (
	"strings"
	"testing"
)

func TestHeadClientETag(t *testing.T) {
	// LFS：X-Linked-Etag 的 sha256 优先（客户端用它校验 LFS 内容）
	if got := headClientETag(strings.Repeat("ab", 32), `"cas-blake3"`); got != `"`+strings.Repeat("ab", 32)+`"` {
		t.Fatalf("lfs etag = %s", got)
	}
	// 非 LFS：回上游 ETag（git blob 对象 ID），统一加引号
	if got := headClientETag("", strings.Repeat("cd", 20)); got != `"`+strings.Repeat("cd", 20)+`"` {
		t.Fatalf("git etag = %s", got)
	}
	if got := headClientETag("", `"`+strings.Repeat("cd", 20)+`"`); got != `"`+strings.Repeat("cd", 20)+`"` {
		t.Fatalf("quoted etag = %s", got)
	}
	if got := headClientETag("", ""); got != "" {
		t.Fatalf("empty etag = %q", got)
	}
}
