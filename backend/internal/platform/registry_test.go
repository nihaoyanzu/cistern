package platform

import (
	"net/http"
	"testing"
)

// 客户端的条件/区间头必须留在本机：透给上游会让 HEAD 探测拿到片段长度
// （Range: bytes=0-99 → 206 + Content-Length:100），并在未命中时把 206 片段当整包入库。
func TestFilterRequestHeadersDropsConditionalAndRange(t *testing.T) {
	h := http.Header{}
	h.Set("Range", "bytes=0-99")
	h.Set("If-Range", `"v1"`)
	h.Set("If-None-Match", `"v1"`)
	h.Set("If-Modified-Since", "Wed, 21 Oct 2015 07:28:00 GMT")
	h.Set("If-Match", `"v1"`)
	h.Set("If-Unmodified-Since", "Wed, 21 Oct 2015 07:28:00 GMT")
	h.Set("Authorization", "Bearer t")
	h.Set("User-Agent", "pip/24.0")

	out := FilterRequestHeaders(h)
	for _, k := range []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since"} {
		if v := out.Get(k); v != "" {
			t.Fatalf("%s leaked upstream: %q", k, v)
		}
	}
	if out.Get("Authorization") != "Bearer t" || out.Get("User-Agent") != "pip/24.0" {
		t.Fatal("non-conditional headers must be preserved")
	}
	if h.Get("Range") == "" {
		t.Fatal("input header was mutated")
	}
}
