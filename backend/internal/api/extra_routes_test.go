package api

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func TestClearCacheRoute(t *testing.T) {
	env := newAPITestEnv(t)
	if _, err := env.srv.cache.PutBytes("clearme", []byte("body"), "text/plain", 3600, cache.Meta{
		SourceURL: "https://up.example/clearme", Kind: "package",
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := env.srv.cache.Get("clearme"); !ok {
		t.Fatal("seed entry missing")
	}
	rec := env.do(t, http.MethodDelete, "/api/v1/cache", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear cache = %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := env.srv.cache.Get("clearme"); ok {
		t.Fatal("entry survived cache clear")
	}
	// 未登录不允许清空
	rec = env.do(t, http.MethodDelete, "/api/v1/cache", "", false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized clear = %d", rec.Code)
	}
}

func TestPyPIVerifyStartAndCancel(t *testing.T) {
	env := newAPITestEnv(t)
	// 放入一个真实 pyPI 包，验证运行会扫描而不是空转
	if _, err := env.srv.cache.PutBytes("verify:pkg", []byte("wheel-bytes"), "application/octet-stream", 3600, cache.Meta{
		SourceURL: "https://files.pythonhosted.org/packages/ab/cd/pkg-1.0-py3-none-any.whl",
		Kind:      "package",
	}); err != nil {
		t.Fatal(err)
	}
	rec := env.do(t, http.MethodPost, "/api/v1/cache/pypi/verify", "", true)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start verify = %d %s", rec.Code, rec.Body.String())
	}
	// 等待扫描结束（同步轮询状态）
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec := env.do(t, http.MethodGet, "/api/v1/cache/pypi/verify", "", true)
		state, _ := env.json(t, rec)["state"].(string)
		if state == "completed" || state == "cancelled" || state == "idle" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("verify stuck in %q", state)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 已运行时再次启动 → 409（直接置状态，避免依赖扫描时长）
	env.srv.verifyMu.Lock()
	env.srv.verifyReport = cacheVerifyReport{State: "running"}
	env.srv.verifyMu.Unlock()
	rec = env.do(t, http.MethodPost, "/api/v1/cache/pypi/verify", "", true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("double start = %d %s", rec.Code, rec.Body.String())
	}
	// 取消运行中的扫描
	rec = env.do(t, http.MethodDelete, "/api/v1/cache/pypi/verify", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel verify = %d %s", rec.Code, rec.Body.String())
	}
	if cancelled, _ := env.json(t, rec)["cancelled"].(bool); !cancelled {
		t.Fatalf("cancel reported %v", env.json(t, rec))
	}
	// 再次取消：重复请求必须安全返回（扫描未退出前仍可能报告 running）
	rec = env.do(t, http.MethodDelete, "/api/v1/cache/pypi/verify", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("second cancel = %d", rec.Code)
	}
}

func TestCatalogHelpers(t *testing.T) {
	env := newAPITestEnv(t)
	s := env.srv

	// setCatalog 填充名字集合并清空搜索缓存
	s.searchCacheMu.Lock()
	s.searchCache = map[string]searchCacheEntry{"x": {}}
	s.searchCacheMu.Unlock()
	at := time.Now()
	s.setCatalog([]string{"requests", "flask"}, "https://pypi.org/simple/", at, false, "")
	size, ready, refreshing, updatedAt, lastErr := s.catalogInfo()
	if size != 2 || !ready || refreshing || !updatedAt.Equal(at) || lastErr != "" {
		t.Fatalf("catalogInfo = %d %v %v %v %q", size, ready, refreshing, updatedAt, lastErr)
	}
	s.searchCacheMu.Lock()
	if len(s.searchCache) != 0 {
		t.Fatal("search cache not cleared")
	}
	s.searchCacheMu.Unlock()
	if s.catalogNameSet["requests"] != struct{}{} {
		t.Fatal("name set missing entry")
	}

	// publishCatalogChunk 必须拷贝入参，避免后续切片复用污染目录
	names := []string{"a", "b"}
	s.publishCatalogChunk(names, "https://pypi.org/simple/", false)
	names[0] = "mutated"
	if size, _, refreshing, _, _ := s.catalogInfo(); size != 2 || refreshing {
		t.Fatalf("publish size=%d refreshing=%v", size, refreshing)
	}
	s.catalogMu.RLock()
	if s.catalogNames[0] != "a" {
		s.catalogMu.RUnlock()
		t.Fatalf("catalog aliased input slice: %v", s.catalogNames)
	}
	s.catalogMu.RUnlock()

	// 新 URL 或过期时间会触发刷新
	if !s.catalogNeedsRefresh() {
		t.Fatal("freshly published catalog with different URL should need refresh")
	}
	s.setCatalog([]string{"a"}, s.catalogRootURL(), time.Now(), false, "")
	if s.catalogNeedsRefresh() {
		t.Fatal("fresh catalog should not need refresh")
	}
	s.setCatalog([]string{"a"}, s.catalogRootURL(), time.Now().Add(-catalogTTL-time.Minute), false, "")
	if !s.catalogNeedsRefresh() {
		t.Fatal("expired catalog should need refresh")
	}

	// 空目录 + nil downloader：刷新立即失败并记录错误（不触网）
	oldDL := s.dl
	s.dl = nil
	t.Cleanup(func() { s.dl = oldDL })
	s.setCatalog(nil, "", time.Time{}, false, "")
	s.triggerCatalogRefreshIfStale(time.Minute)
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.catalogMu.RLock()
		lastErr := s.catalogLastErr
		refreshing := s.catalogRefreshing
		s.catalogMu.RUnlock()
		if !refreshing && lastErr != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("refresh did not finish: err=%q refreshing=%v", lastErr, refreshing)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCatalogFileRoundTrip(t *testing.T) {
	env := newAPITestEnv(t)
	s := env.srv
	names := []string{"aaa", "bbb", "ccc"}
	at := time.Now().UTC().Truncate(time.Second)
	if err := s.saveCatalogFile(names, "https://pypi.org/simple/", at); err != nil {
		t.Fatal(err)
	}
	got, gotAt, url, err := s.loadCatalogFile()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(names) {
		t.Fatalf("names = %v", got)
	}
	for i := range names {
		if got[i] != names[i] {
			t.Fatalf("names = %v", got)
		}
	}
	if !gotAt.Equal(at) {
		t.Fatalf("updated_at = %v, want %v", gotAt, at)
	}
	if url != "https://pypi.org/simple/" {
		t.Fatalf("url = %q", url)
	}

	// 缺文件 / 坏 magic 都应报错而不是返回半截目录
	_ = os.Remove(s.catalogPath())
	if _, _, _, err := s.loadCatalogFile(); err == nil {
		t.Fatal("missing catalog file loaded")
	}
	if err := os.MkdirAll(s.catalogDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.catalogPath(), []byte("bogus\n---\nname\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.loadCatalogFile(); err == nil {
		t.Fatal("invalid magic accepted")
	}
}

func TestEnsureCatalogLoadedWithoutFile(t *testing.T) {
	env := newAPITestEnv(t)
	s := env.srv
	s.setCatalog(nil, "", time.Time{}, false, "")
	oldDL := s.dl
	s.dl = nil
	t.Cleanup(func() { s.dl = oldDL })
	s.ensureCatalogLoaded()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.catalogMu.RLock()
		refreshing := s.catalogRefreshing
		s.catalogMu.RUnlock()
		if !refreshing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ensureCatalogLoaded refresh hung")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
