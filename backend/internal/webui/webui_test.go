package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFSContainsIndex(t *testing.T) {
	fsys := FS()
	if fsys == nil {
		t.Fatal("FS returned nil")
	}
	f, err := fsys.Open("index.html")
	if err != nil {
		t.Fatalf("index.html missing: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		t.Fatalf("index.html empty: %v", err)
	}
}

func TestHandler(t *testing.T) {
	h := Handler()

	// 根路径返回 index.html
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("root: code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec.Body.Len() == 0 {
		t.Fatal("root body empty")
	}

	// 前端路由回退到 index.html
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/packages/local", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<") {
		t.Fatalf("spa fallback: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// 存在的静态文件走 FileServer
	idx, err := FS().Open("index.html")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(idx)
	_ = idx.Close()
	// FileServer 会把 /index.html 永久重定向到 /
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodHead, "/index.html", nil))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "./" {
		t.Fatalf("head static: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// HEAD 根路径也允许
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodHead, "/unknown", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("head fallback code=%d", rec.Code)
	}
	if len(data) == 0 {
		t.Fatal("index data empty")
	}

	// 非 GET/HEAD 拒绝
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rec = httptest.NewRecorder()
		h(rec, httptest.NewRequest(m, "/", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: code=%d", m, rec.Code)
		}
	}

	// 目录路径不应直接暴露（回退 index.html）
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/assets/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("dir path code=%d", rec.Code)
	}
}
