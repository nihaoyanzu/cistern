package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/auth"
	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/prefetch"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
	"github.com/nihaoyanzu/cistern/internal/scheduler"
	"github.com/nihaoyanzu/cistern/internal/store"
	"github.com/nihaoyanzu/cistern/internal/traffic"
)

type apiTestEnv struct {
	srv   *Server
	token string
	stop  context.CancelFunc
}

func newAPITestEnv(t *testing.T) *apiTestEnv {
	t.Helper()
	dir := t.TempDir()
	cfgMgr, err := config.Open(config.Bootstrap{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cfgMgr.Close() })
	cfg := cfgMgr.Get()
	cacheMgr, err := cache.New(t.TempDir(), 1, cfgMgr.Store())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheMgr.Close() })
	log := zap.NewNop()
	limiters := ratelimit.NewRegistry(cfg.RateLimit, cfg.Scheduler.Prefetch.IdleQuotaRatio)
	sched := scheduler.New(limiters, func() config.SchedulerConfig { return cfgMgr.Get().Scheduler }, log)
	tr := traffic.New(cfgMgr.Store())
	t.Cleanup(tr.Close)
	dl := downloader.New(cacheMgr, limiters, "", log, func() float64 { return 1 }, tr)
	pf := prefetch.New(cfgMgr, cacheMgr, dl, sched, log)
	ctx, cancel := context.WithCancel(context.Background())
	pf.Start(ctx)
	t.Cleanup(cancel)

	db, err := store.Open("", dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	authSvc, err := auth.New(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfgMgr, cacheMgr, dl, limiters, sched, pf, authSvc, tr, log)
	token, err := authSvc.Login(context.Background(), "admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	return &apiTestEnv{srv: srv, token: token, stop: cancel}
}

func (e *apiTestEnv) do(t *testing.T, method, target, body string, auth bool) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if auth {
		r.Header.Set("Authorization", "Bearer "+e.token)
	}
	rec := httptest.NewRecorder()
	e.srv.Routes().ServeHTTP(rec, r)
	return rec
}

func (e *apiTestEnv) json(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid json (%d): %s", rec.Code, rec.Body.String())
	}
	return out
}

func TestAdminRoutesSmoke(t *testing.T) {
	env := newAPITestEnv(t)

	rec := env.do(t, http.MethodGet, "/health", "", false)
	if rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("health = %d", rec.Code)
	}

	// 未登录
	rec = env.do(t, http.MethodGet, "/api/v1/stats", "", false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized stats = %d", rec.Code)
	}
	// 登录失败
	rec = env.do(t, http.MethodPost, "/api/v1/login", `{"username":"admin","password":"nope"}`, false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login = %d %s", rec.Code, rec.Body.String())
	}
	// 登录成功
	rec = env.do(t, http.MethodPost, "/api/v1/login", `{"username":"admin","password":"admin"}`, false)
	if rec.Code != http.StatusOK || env.json(t, rec)["token"] == "" {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}

	for _, path := range []string{
		"/api/v1/me",
		"/api/v1/stats",
		"/api/v1/access?page=1&page_size=5",
		"/api/v1/queue?page=1&page_size=5&status=all&priority=running",
		"/api/v1/cache",
		"/api/v1/config",
		"/api/v1/public/stats",
		"/api/v1/cache/pypi/verify",
		"/api/v1/packages?platform=docker",
		"/api/v1/packages?platform=pypi",
	} {
		rec := env.do(t, http.MethodGet, path, "", true)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body.String())
		}
	}

	// 队列清理参数校验
	rec = env.do(t, http.MethodDelete, "/api/v1/queue?mode=bogus", "", true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad clear mode = %d", rec.Code)
	}
	rec = env.do(t, http.MethodDelete, "/api/v1/queue?mode=finished", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear finished = %d %s", rec.Code, rec.Body.String())
	}

	// 预取入队 / 取消
	rec = env.do(t, http.MethodPost, "/api/v1/prefetch", `{"urls":[]}`, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty prefetch = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.do(t, http.MethodPost, "/api/v1/prefetch", `{"urls":["https://files.example/a.bin"],"platform":""}`, true)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("prefetch = %d %s", rec.Code, rec.Body.String())
	}
	if n, _ := env.json(t, rec)["enqueued"].(float64); n != 1 {
		t.Fatalf("enqueued = %v", env.json(t, rec)["enqueued"])
	}
	rec = env.do(t, http.MethodDelete, "/api/v1/prefetch?scope=all", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel prefetch = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.do(t, http.MethodDelete, "/api/v1/prefetch", "", true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cancel without id = %d", rec.Code)
	}

	// 访问探测：未知平台不产生模块
	rec = env.do(t, http.MethodPost, "/api/v1/config/test", `{"platforms":{"unknown":{"enabled":true,"upstream":"https://example.test"}}}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("access test = %d %s", rec.Code, rec.Body.String())
	}
	// 非法 JSON
	rec = env.do(t, http.MethodPost, "/api/v1/config/test", `{`, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad access test = %d", rec.Code)
	}
}

func TestPublicAndPackageEntryRoutes(t *testing.T) {
	env := newAPITestEnv(t)
	rec := env.do(t, http.MethodGet, "/api/v1/public/guide", "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("guide = %d", rec.Code)
	}
	// 无签名下载链接应被拒绝
	rec = env.do(t, http.MethodGet, "/api/v1/packages/entry/file?key=nope", "", false)
	if rec.Code == http.StatusOK {
		t.Fatalf("unsigned entry file accepted: %s", rec.Body.String())
	}
	// 缺少 name
	rec = env.do(t, http.MethodGet, "/api/v1/packages/detail", "", true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("detail without name = %d", rec.Code)
	}
	// 未知平台的本地包详情
	rec = env.do(t, http.MethodGet, "/api/v1/packages/detail?platform=docker&name=missing", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail unknown platform = %d %s", rec.Code, rec.Body.String())
	}
}
