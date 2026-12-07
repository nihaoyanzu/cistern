package downloader

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func putServedEntry(t *testing.T, engine *Engine, key, body string, ttl int) *cache.Entry {
	t.Helper()
	ent, err := engine.cache.PutBytes(key, []byte(body), "text/plain", ttl, cache.Meta{
		SourceURL: "https://mirror.test/" + key,
		Kind:      "package",
	})
	if err != nil {
		t.Fatal(err)
	}
	return ent
}

func TestServeCachedEntryFullAndRange(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	ent := putServedEntry(t, engine, "serve-full", "0123456789", 600)

	rec := httptest.NewRecorder()
	label, err := engine.ServeCachedEntry(rec, ent, true, "", "")
	if err != nil || label != "hit" {
		t.Fatalf("label=%q err=%v", label, err)
	}
	res := rec.Result()
	defer res.Body.Close()
	if res.StatusCode != 200 || rec.Body.String() != "0123456789" {
		t.Fatalf("status=%d body=%q", res.StatusCode, rec.Body.String())
	}
	if res.Header.Get("X-Cache") != "HIT" || res.Header.Get("X-Cistern-Boost") != "1" ||
		res.Header.Get("Accept-Ranges") != "bytes" || res.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("headers = %v", res.Header)
	}

	rec = httptest.NewRecorder()
	label, err = engine.ServeCachedEntry(rec, ent, false, "bytes=2-5", "HIT")
	if err != nil || label != "hit" {
		t.Fatalf("label=%q err=%v", label, err)
	}
	res = rec.Result()
	defer res.Body.Close()
	if res.StatusCode != http.StatusPartialContent || rec.Body.String() != "2345" {
		t.Fatalf("status=%d body=%q", res.StatusCode, rec.Body.String())
	}
	if got := res.Header.Get("Content-Range"); got != "bytes 2-5/10" {
		t.Fatalf("content-range = %q", got)
	}
}

func TestServeCachedEntryInvalidRange(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	ent := putServedEntry(t, engine, "serve-416", "abc", 600)

	rec := httptest.NewRecorder()
	label, err := engine.ServeCachedEntry(rec, ent, false, "bytes=9-20", "")
	if err != nil || label != "hit" {
		t.Fatalf("label=%q err=%v", label, err)
	}
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes */3" {
		t.Fatalf("content-range = %q", got)
	}
}

func TestServeCachedEntryMissingAndStale(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	if _, err := engine.ServeCachedEntry(httptest.NewRecorder(), nil, false, "", ""); err == nil {
		t.Fatal("nil entry should error")
	}
	if _, err := engine.ServeCachedEntry(httptest.NewRecorder(), &cache.Entry{}, false, "", ""); err == nil {
		t.Fatal("empty key should error")
	}
	missing := &cache.Entry{Key: "serve-missing"}
	if _, err := engine.ServeCachedEntry(httptest.NewRecorder(), missing, false, "", ""); err == nil {
		t.Fatal("missing cache entry should error")
	}

	ent := putServedEntry(t, engine, "serve-stale", "stale-body", 1)
	time.Sleep(1100 * time.Millisecond)
	if _, err := engine.ServeCachedEntry(httptest.NewRecorder(), ent, false, "", ""); err == nil {
		t.Fatal("expired entry should not be served as fresh")
	}
	rec := httptest.NewRecorder()
	label, err := engine.ServeCachedEntry(rec, ent, false, "", "STALE")
	if err != nil || label != "stale" {
		t.Fatalf("label=%q err=%v", label, err)
	}
	if rec.Body.String() != "stale-body" {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestServeCachedFileHeadersAndSeekError(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	ent := putServedEntry(t, engine, "serve-file", "payload", 600)
	ent.RepoCommit = "deadbeef"
	ent.ETag = ""

	_, f, ok := engine.cache.Open(ent.Key)
	if !ok {
		t.Fatal("open failed")
	}
	rec := httptest.NewRecorder()
	label, err := engine.ServeCachedFile(rec, ent, f, false, "", "")
	_ = f.Close()
	if err != nil || label != "hit" {
		t.Fatalf("label=%q err=%v", label, err)
	}
	res := rec.Result()
	defer res.Body.Close()
	if res.Header.Get("X-Repo-Commit") != "deadbeef" || res.Header.Get("ETag") == "" {
		t.Fatalf("headers = %v", res.Header)
	}

	// 已关闭的 fd：Seek 失败应返回错误而不是 panic 或返回 200 空响应。
	closed, f2, ok := engine.cache.Open(ent.Key)
	if !ok || closed == nil {
		t.Fatal("open failed")
	}
	_ = f2.Close()
	rec = httptest.NewRecorder()
	if _, err := engine.ServeCachedFile(rec, ent, f2, false, "bytes=1-2", ""); err == nil {
		t.Fatal("expected seek error on closed file")
	}
}

type failingWriter struct{ header http.Header }

func (f *failingWriter) Header() http.Header {
	if f.header == nil {
		f.header = make(http.Header)
	}
	return f.header
}
func (f *failingWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }
func (f *failingWriter) WriteHeader(int)           {}

func TestServeCachedFileWriteError(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	ent := putServedEntry(t, engine, "serve-write-err", strings.Repeat("x", 64), 600)
	_, f, ok := engine.cache.Open(ent.Key)
	if !ok {
		t.Fatal("open failed")
	}
	defer f.Close()
	if _, err := engine.ServeCachedFile(&failingWriter{}, ent, f, false, "", ""); err == nil {
		t.Fatal("expected write error")
	}
}

func TestServeCachedFileDigestAsETag(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	ent, err := engine.cache.PutBytes("serve-digest-etag", []byte("abc"), "text/plain", 600, cache.Meta{
		SourceURL:     "https://mirror.test/serve-digest-etag",
		Kind:          "package",
		Digest:        strings.Repeat("a", 64),
		DigestTrusted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, f, ok := engine.cache.Open(ent.Key)
	if !ok {
		t.Fatal("open failed")
	}
	defer f.Close()
	rec := httptest.NewRecorder()
	if _, err := engine.ServeCachedFile(rec, ent, f, false, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := rec.Header().Get("ETag"); got != `"`+strings.Repeat("a", 64)+`"` {
		t.Fatalf("etag = %q", got)
	}
}
