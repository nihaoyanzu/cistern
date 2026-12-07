package downloader

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// HF 的 X-Linked-Etag 只出现在重定向链的 Hub 响应上，最终 CAS/CDN 响应没有；
// 探测必须靠 ctx 上的 Hub 收集器兜底，否则内容摘要会静默丢失。
func TestHeadProbeKeepsDigestFromRedirectChain(t *testing.T) {
	const claim = "9922e8996d0c7e24c7f4e7a5d9c5b7303549f4ee94de0f1138b103014b51be13"
	payload := bytes.Repeat([]byte("z"), 1024)

	mux := http.NewServeMux()
	mux.HandleFunc("/resolve/main/model.bin", func(w http.ResponseWriter, r *http.Request) {
		// Hub 响应：只有这里带内容摘要
		w.Header().Set("X-Linked-Etag", `"`+claim+`"`)
		w.Header().Set("X-Linked-Size", "1024")
		w.Header().Set("X-Repo-Commit", "0123456789abcdef")
		http.Redirect(w, r, "/cas/object", http.StatusFound)
	})
	mux.HandleFunc("/cas/object", func(w http.ResponseWriter, r *http.Request) {
		// CAS 响应：只有 CAS 自己的 ETag
		w.Header().Set("ETag", `"cas-hash"`)
		w.Header().Set("Content-Length", "1024")
		_, _ = w.Write(payload)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	engine, _ := newDownloadEngine(t)
	size, _, finalURL, linked, err := engine.HeadProbe(context.Background(), srv.URL+"/resolve/main/model.bin", nil)
	if err != nil {
		t.Fatal(err)
	}
	if size != 1024 {
		t.Fatalf("size = %d, want 1024", size)
	}
	if linked != claim {
		t.Fatalf("linked digest = %q, want %q", linked, claim)
	}
	if finalURL != srv.URL+"/cas/object" {
		t.Fatalf("finalURL = %q, want CAS url", finalURL)
	}
}

// 最终响应自己也带内容摘要时（无重定向），同样要取到。
func TestHeadProbeReadsDigestFromFinalResponse(t *testing.T) {
	const claim = "db3ccef727493272bd338ca87a3e186caaf5fe442118de1c561f7e07ac15a70e"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Linked-Etag", `"`+claim+`"`)
		w.Header().Set("Content-Length", "8")
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.WriteString(w, "12345678")
	}))
	defer srv.Close()

	engine, _ := newDownloadEngine(t)
	_, _, _, linked, err := engine.HeadProbe(context.Background(), srv.URL+"/file", nil)
	if err != nil {
		t.Fatal(err)
	}
	if linked != claim {
		t.Fatalf("linked digest = %q, want %q", linked, claim)
	}
}
