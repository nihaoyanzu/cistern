package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
)

func TestHFMutableFileURLMatrix(t *testing.T) {
	cases := map[string]bool{
		"https://h.example/org/repo/resolve/main/model.bin":                                 true,
		"https://h.example/org/repo/resolve/v1.0/model.bin":                                 true,
		"https://h.example/org/repo/raw/main/config.json":                                   true,
		"https://h.example/org/repo/resolve/0123456789abcdef0123456789abcdef01234567/a.bin": false,
		"https://h.example/org/repo/resolve/0123456789ABCDEF0123456789ABCDEF01234567/a.bin": false,
		"https://h.example/org/repo/resolve/not40hex/a.bin":                                 true,
		"https://h.example/org/repo/resolve/main/":                                          true,
		"https://h.example/org/repo/resolve/":                                               false,
		"https://h.example/org/repo/resolve":                                                false,
		"https://h.example/api/models/org/repo":                                             false,
		"":                                                                                  false,
	}
	for in, want := range cases {
		if got := hfMutableFileURL(in); got != want {
			t.Errorf("hfMutableFileURL(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestHFRevisionMatchesMatrix(t *testing.T) {
	entry := &cache.Entry{Size: 100, UpstreamETag: `"e1"`, RepoCommit: "c1"}
	cases := []struct {
		size   int64
		etag   string
		commit string
		want   bool
	}{
		{100, `"e1"`, "c1", true},
		{100, `"e1"`, "C1", true},
		{100, `"e1"`, "c2", false},
		{100, `"e2"`, "", false},
		{100, `"e2"`, "c1", true},
		{101, `"e1"`, "c1", false},
		{100, "", "", false},
	}
	for _, c := range cases {
		if got := hfRevisionMatches(entry, c.size, c.etag, c.commit); got != c.want {
			t.Errorf("hfRevisionMatches(size=%d etag=%q commit=%q) = %v, want %v", c.size, c.etag, c.commit, got, c.want)
		}
	}
}

func TestWriteTrackUnwrapAndFlush(t *testing.T) {
	rec := httptest.NewRecorder()
	tw := &writeTrack{ResponseWriter: rec}
	if tw.Unwrap() != rec {
		t.Fatal("Unwrap did not return underlying writer")
	}
	tw.WriteHeader(http.StatusTeapot)
	tw.Flush()
	if !rec.Flushed {
		t.Fatal("Flush did not reach underlying writer")
	}
	if !tw.wrote || rec.Code != http.StatusTeapot {
		t.Fatalf("wrote=%v code=%d", tw.wrote, rec.Code)
	}
	// 底层不支持 Flush 时不应 panic
	tw2 := &writeTrack{ResponseWriter: nonFlusherWriter{}}
	tw2.Flush()
	if tw2.wrote {
		t.Fatal("Flush marked wrote")
	}
}

type nonFlusherWriter struct{}

func (nonFlusherWriter) Header() http.Header         { return http.Header{} }
func (nonFlusherWriter) Write(b []byte) (int, error) { return len(b), nil }
func (nonFlusherWriter) WriteHeader(int)             {}

func TestServeDownloadResultWrapper(t *testing.T) {
	m := newTestCache(t)
	ent, err := m.PutBytes("wrapper:test", []byte("hello"), "text/plain", 3600, cache.Meta{SourceURL: "https://up.example/x", Kind: "package"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cache: m}
	rec := httptest.NewRecorder()
	label, err := s.serveDownloadResult(rec, &downloader.Result{Entry: ent, Size: 5, FromCache: true}, false)
	if err != nil || label != "hit" {
		t.Fatalf("serveDownloadResult = %q %v", label, err)
	}
	if rec.Body.String() != "hello" {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestServePackageHitVariants(t *testing.T) {
	env := newProxyTestEnv(t, nil)
	body := []byte("0123456789abcdef")
	ent, err := env.cache.PutBytes("hit:test", body, "application/octet-stream", 3600, cache.Meta{
		SourceURL:  "https://up.example/x",
		Kind:       "package",
		RepoCommit: "deadbeef",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 零长度条目：删除并报 502
	zero := &cache.Entry{Key: "hit:zero", Size: 0}
	rec := httptest.NewRecorder()
	if label, _, err := env.srv.servePackageHit(rec, httptest.NewRequest(http.MethodGet, "/x", nil), zero, nil, false, nil, nil); err == nil || label != "miss" {
		t.Fatalf("zero size = %q %v", label, err)
	}
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("zero size code = %d", rec.Code)
	}

	etag := ent.ETag
	if etag == "" {
		etag = `"` + ent.Digest + `"`
	}
	var hit, progress bool
	// 条件请求 304
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	label, strategy, err := env.srv.servePackageHit(rec, req, ent, nil, true,
		func() { hit = true }, func(done, total int64) {
			progress = true
			if done != int64(len(body)) || total != int64(len(body)) {
				t.Errorf("progress = %d/%d", done, total)
			}
		})
	if err != nil || label != "hit" || strategy != "cache" {
		t.Fatalf("304 = %q %q %v", label, strategy, err)
	}
	if rec.Code != http.StatusNotModified {
		t.Fatalf("304 code = %d", rec.Code)
	}
	if got := rec.Header().Get("X-Repo-Commit"); got != "deadbeef" {
		t.Fatalf("304 repo commit = %q", got)
	}
	if !hit || !progress {
		t.Fatalf("callbacks hit=%v progress=%v", hit, progress)
	}

	// HEAD 200
	rec = httptest.NewRecorder()
	label, _, err = env.srv.servePackageHit(rec, httptest.NewRequest(http.MethodHead, "/x", nil), ent, nil, false, nil, nil)
	if err != nil || label != "hit" || rec.Code != http.StatusOK {
		t.Fatalf("HEAD = %q %d %v", label, rec.Code, err)
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Fatalf("HEAD length = %q", got)
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("accept ranges = %q", got)
	}

	// GET 缺少 fd → 502
	rec = httptest.NewRecorder()
	if _, _, err := env.srv.servePackageHit(rec, httptest.NewRequest(http.MethodGet, "/x", nil), ent, nil, false, nil, nil); err == nil {
		t.Fatal("GET without file handle succeeded")
	}
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("no fd code = %d", rec.Code)
	}

	// GET 正常 + Range
	_, f, ok := env.cache.Open(ent.Key)
	if !ok {
		t.Fatal("open cached entry failed")
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Range", "bytes=0-3")
	label, strategy, err = env.srv.servePackageHit(rec, req, ent, f, false, nil, nil)
	if err != nil || label != "hit" || strategy != "cache" {
		t.Fatalf("range = %q %q %v", label, strategy, err)
	}
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "0123" {
		t.Fatalf("range = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); !strings.Contains(got, "bytes 0-3/16") {
		t.Fatalf("content-range = %q", got)
	}

	// 不支持的方法
	rec = httptest.NewRecorder()
	if _, _, err := env.srv.servePackageHit(rec, httptest.NewRequest(http.MethodPost, "/x", nil), ent, nil, false, nil, nil); err == nil {
		t.Fatal("POST accepted")
	}
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST code = %d", rec.Code)
	}
}

func TestBackfillHFRepoCommit(t *testing.T) {
	var headHits int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headHits++
		w.Header().Set("X-Repo-Commit", "0123456789abcdef0123456789abcdef01234567")
		w.Header().Set("Content-Length", "4")
		w.Header().Set("ETag", `"abc"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, nil)

	ent, err := env.cache.PutBytes("backfill:test", []byte("body"), "application/octet-stream", 3600, cache.Meta{SourceURL: "https://up.example/x", Kind: "package"})
	if err != nil {
		t.Fatal(err)
	}
	env.srv.backfillHFRepoCommit(context.Background(), ent, upstream.URL+"/org/repo/resolve/main/a.bin", nil)
	if ent.RepoCommit == "" {
		t.Fatal("repo commit not backfilled")
	}
	if headHits == 0 {
		t.Fatal("no HEAD issued")
	}
	stored, ok := env.cache.Get(ent.Key)
	if !ok || stored.RepoCommit != ent.RepoCommit {
		t.Fatalf("persisted commit = %q ok=%v", stored.RepoCommit, ok)
	}

	// 已有 commit / nil entry / 空 URL：直接返回，不发请求
	before := headHits
	env.srv.backfillHFRepoCommit(context.Background(), ent, upstream.URL, nil)
	env.srv.backfillHFRepoCommit(context.Background(), nil, upstream.URL, nil)
	env.srv.backfillHFRepoCommit(context.Background(), &cache.Entry{Key: "x"}, "", nil)
	if headHits != before {
		t.Fatalf("unexpected HEAD for already-filled entry (hits=%d)", headHits-before)
	}
}

func TestHFCachedRevisionCurrent(t *testing.T) {
	var size int64 = 4
	var etag = `"abc"`
	var commit = "0123456789abcdef0123456789abcdef01234567"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Repo-Commit", commit)
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, nil)
	rawURL := upstream.URL + "/org/repo/resolve/main/a.bin"
	entry := &cache.Entry{Size: 4, UpstreamETag: etag, RepoCommit: commit}

	rec := httptest.NewRecorder()
	if !env.srv.hfCachedRevisionCurrent(context.Background(), rec, entry, rawURL, nil) {
		t.Fatal("matching revision rejected")
	}
	if rec.Header().Get("Warning") != "" {
		t.Fatalf("unexpected warning %q", rec.Header().Get("Warning"))
	}

	// 大小变化 → 过期
	size = 5
	rec = httptest.NewRecorder()
	if env.srv.hfCachedRevisionCurrent(context.Background(), rec, entry, rawURL, nil) {
		t.Fatal("size change not detected")
	}
	size = 4

	// commit 变化 → 过期
	commit = "ffffffffffffffffffffffffffffffffffffffff"
	if env.srv.hfCachedRevisionCurrent(context.Background(), httptest.NewRecorder(), entry, rawURL, nil) {
		t.Fatal("commit change not detected")
	}

	// 上游不可达 → 继续使用离线缓存，并标记 Warning
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	rec = httptest.NewRecorder()
	if !env.srv.hfCachedRevisionCurrent(context.Background(), rec, entry, deadURL+"/org/repo/resolve/main/a.bin", nil) {
		t.Fatal("offline cache rejected")
	}
	if got := rec.Header().Get("Warning"); !strings.Contains(got, "stale") {
		t.Fatalf("warning = %q", got)
	}
}

func TestServePackageHitMissingEntryGenericETag(t *testing.T) {
	env := newProxyTestEnv(t, nil)
	// 无 Digest / 无 ETag → 生成弱 ETag，If-None-Match 仍可命中
	ent, err := env.cache.PutBytes("generic:etag", []byte("abc"), "", 3600, cache.Meta{SourceURL: "https://up.example/x", Kind: "package"})
	if err != nil {
		t.Fatal(err)
	}
	ent.Digest = ""
	ent.ETag = ""
	weak := fmtETag(ent.Size)
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("If-None-Match", weak)
	rec := httptest.NewRecorder()
	if _, _, err := env.srv.servePackageHit(rec, req, ent, nil, false, nil, nil); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNotModified {
		t.Fatalf("weak etag = %d", rec.Code)
	}
}

func fmtETag(size int64) string { return `W/"` + strconv.FormatInt(size, 10) + `"` }

// 预取 metadata 走 GetOrDownload + serveDownloadResult；命中后应直接回缓存内容。
func TestHandleMetadataPrefetchServesCached(t *testing.T) {
	meta := []byte("Metadata-Version: 2.1\nName: prefetch-pkg\n")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(meta)))
		w.Header().Set("ETag", `"meta-p"`)
		if r.Method != http.MethodHead {
			_, _ = w.Write(meta)
		}
	}))
	defer upstream.Close()
	env := newProxyTestEnv(t, func(c *config.Config) {
		c.Cache.IndexTTLSeconds = 60
		c.Platforms["pypi"] = config.PlatformConfig{
			Enabled: true, Upstream: upstream.URL + "/simple", FileUpstream: upstream.URL,
			MetadataUpstream: upstream.URL,
		}
	})
	target := "http://mirror.test/packages/ab/cd/prefetch-1.0-py3-none-any.whl.metadata"
	rec := env.do(t, http.MethodGet, target, map[string]string{"X-Cistern-Priority": "prefetch"})
	if rec.Code != http.StatusOK || rec.Body.String() != string(meta) {
		t.Fatalf("prefetch metadata = %d %q", rec.Code, rec.Body.String())
	}
	// 第二次预取应命中本地缓存（X-Cache: HIT）
	rec = env.do(t, http.MethodGet, target, map[string]string{"X-Cistern-Priority": "prefetch"})
	if rec.Code != http.StatusOK || rec.Body.String() != string(meta) {
		t.Fatalf("second prefetch = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Cache"); got != "HIT" {
		t.Fatalf("second prefetch X-Cache = %q", got)
	}
}
