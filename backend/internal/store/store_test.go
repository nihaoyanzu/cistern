package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := Open("", dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestSQLiteURLDetection(t *testing.T) {
	sqlite := []string{
		"sqlite:/tmp/x.db",
		"sqlite:///tmp/x.db",
		"file:/tmp/x.db",
		"file:///tmp/x.db?_pragma=busy_timeout(5000)",
		"/data/cistern.db",
		"cistern.sqlite",
		"cistern.sqlite3",
		"SQLITE:/tmp/x.db",
	}
	for _, u := range sqlite {
		if !isSQLiteURL(u) {
			t.Errorf("isSQLiteURL(%q) = false, want true", u)
		}
	}
	for _, u := range []string{
		"postgres://user:pass@localhost:5432/db",
		"postgresql://localhost/db",
		"host=localhost user=postgres",
	} {
		if isSQLiteURL(u) {
			t.Errorf("isSQLiteURL(%q) = true, want false", u)
		}
	}
}

func TestSQLitePathResolution(t *testing.T) {
	dir := t.TempDir()
	if got, want := sqlitePath("", dir), filepath.Join(dir, "cistern.db"); got != want {
		t.Errorf("empty URL -> %q, want %q", got, want)
	}
	if got, want := sqlitePath("", dir), filepath.Join(dir, "cistern.db"); got != want {
		t.Errorf("repeat -> %q, want %q", got, want)
	}
	// 旧库回退：cistern.db 不存在时继续用 mirrorhub.db，不丢用户配置
	prev := filepath.Join(dir, "mirrorhub.db")
	if err := os.WriteFile(prev, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sqlitePath("", dir); got != prev {
		t.Errorf("legacy fallback -> %q, want %q", got, prev)
	}
	// 新库存在时优先新库
	next := filepath.Join(dir, "cistern.db")
	if err := os.WriteFile(next, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sqlitePath("", dir); got != next {
		t.Errorf("existing new db -> %q, want %q", got, next)
	}

	for _, c := range []struct{ in, want string }{
		{"sqlite:/tmp/a.db", "/tmp/a.db"},
		{"sqlite:///tmp/a.db", "/tmp/a.db"},
		{"file:/tmp/a.db?x=1", "/tmp/a.db"},
		{"file:///tmp/a.db", "/tmp/a.db"},
		{"/tmp/a.db", "/tmp/a.db"},
	} {
		if got := sqlitePath(c.in, dir); got != c.want {
			t.Errorf("sqlitePath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// $n → ? 的转换必须按出现顺序处理多位数占位符，否则 SQLite 绑定会错位。
func TestPlaceholderRewrite(t *testing.T) {
	s := &Store{dial: dialectSQLite}
	got := s.q("UPDATE t SET a = $1, b = $12 WHERE c = $2")
	if strings.Contains(got, "$") {
		t.Fatalf("placeholders left: %q", got)
	}
	if strings.Count(got, "?") != 3 {
		t.Fatalf("want 3 placeholders, got %q", got)
	}
	// 参数顺序与出现顺序一致：$1 → ?1, $12 → ?2, $2 → ?3
	if got != "UPDATE t SET a = ?, b = ? WHERE c = ?" {
		t.Fatalf("got %q", got)
	}

	pg := &Store{dial: dialectPostgres}
	if q := pg.q("SELECT $1"); q != "SELECT $1" {
		t.Fatalf("postgres placeholder rewritten: %q", q)
	}
}

func TestPutGetJSONRoundTrip(t *testing.T) {
	s := openTemp(t)
	ctx := ctxT(t)

	type payload struct {
		A string   `json:"a"`
		B int      `json:"b"`
		C []string `json:"c"`
	}
	in := payload{A: "值", B: 42, C: []string{"x", "y"}}

	if ok, err := s.GetJSON(ctx, "missing", &payload{}); err != nil || ok {
		t.Fatalf("missing key: ok=%v err=%v, want false/nil", ok, err)
	}
	if err := s.PutJSON(ctx, "k1", in); err != nil {
		t.Fatalf("put: %v", err)
	}
	var out payload
	ok, err := s.GetJSON(ctx, "k1", &out)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if out.A != in.A || out.B != in.B || len(out.C) != 2 {
		t.Fatalf("got %+v, want %+v", out, in)
	}

	// upsert：已有键必须被覆盖，不能报唯一约束
	if err := s.PutJSON(ctx, "k1", payload{A: "new"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	out = payload{}
	if _, err := s.GetJSON(ctx, "k1", &out); err != nil {
		t.Fatal(err)
	}
	if out.A != "new" || out.B != 0 {
		t.Fatalf("upsert did not replace value: %+v", out)
	}
}

func TestPutJSONRejectsUnmarshalableValue(t *testing.T) {
	s := openTemp(t)
	if err := s.PutJSON(ctxT(t), "bad", make(chan int)); err == nil {
		t.Fatal("want marshal error for chan value")
	}
}

func TestAdminUserLifecycle(t *testing.T) {
	s := openTemp(t)
	ctx := ctxT(t)

	if err := s.EnsureAdminUser(ctx, "admin", "hash-1"); err != nil {
		t.Fatal(err)
	}
	hash, err := s.GetAdminPasswordHash(ctx, "admin")
	if err != nil || hash != "hash-1" {
		t.Fatalf("hash=%q err=%v", hash, err)
	}
	// 幂等：已有管理员时不能覆盖现有密码
	if err := s.EnsureAdminUser(ctx, "admin", "hash-2"); err != nil {
		t.Fatal(err)
	}
	if hash, _ := s.GetAdminPasswordHash(ctx, "admin"); hash != "hash-1" {
		t.Fatalf("EnsureAdminUser overwrote hash: %q", hash)
	}

	if err := s.UpdateAdminPasswordHash(ctx, "admin", "hash-3"); err != nil {
		t.Fatal(err)
	}
	if hash, _ := s.GetAdminPasswordHash(ctx, "admin"); hash != "hash-3" {
		t.Fatalf("hash after update = %q", hash)
	}

	// 不存在的用户：查询报错，更新返回 ErrNoRows（调用方据此判断）
	if _, err := s.GetAdminPasswordHash(ctx, "ghost"); err == nil {
		t.Fatal("want error for unknown user")
	}
	if err := s.UpdateAdminPasswordHash(ctx, "ghost", "x"); err != sql.ErrNoRows {
		t.Fatalf("update unknown user = %v, want sql.ErrNoRows", err)
	}
}

// 重开同一目录必须保留配置与管理员（SQLite 落盘 + 建表幂等）。
func TestReopenPersistsState(t *testing.T) {
	dir := t.TempDir()
	s, err := Open("", dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := ctxT(t)
	if err := s.PutJSON(ctx, "cfg", map[string]int{"n": 7}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAdminUser(ctx, "admin", "hash"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open("", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var out map[string]int
	ok, err := s2.GetJSON(ctx, "cfg", &out)
	if err != nil || !ok || out["n"] != 7 {
		t.Fatalf("after reopen: ok=%v err=%v out=%v", ok, err, out)
	}
	if h, _ := s2.GetAdminPasswordHash(ctx, "admin"); h != "hash" {
		t.Fatalf("admin lost after reopen: %q", h)
	}
}

func TestOpenCreatesParentDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "deeper")
	s, err := Open("", dir)
	if err != nil {
		t.Fatalf("open with missing dirs: %v", err)
	}
	defer s.Close()
	if _, err := os.Stat(filepath.Join(dir, "cistern.db")); err != nil {
		t.Fatalf("db file missing: %v", err)
	}
}

func TestCloseNilSafe(t *testing.T) {
	if err := (&Store{}).Close(); err != nil {
		t.Fatalf("nil Close: %v", err)
	}
}
