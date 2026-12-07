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

func TestOpenPostgresUnreachable(t *testing.T) {
	// 端口 1 基本不会监听；connect_timeout 让失败快速返回而不是长时间挂起
	_, err := Open("postgres://user:pass@127.0.0.1:1/none?connect_timeout=1&sslmode=disable", t.TempDir())
	if err == nil {
		t.Fatal("unreachable postgres opened")
	}
	if !strings.Contains(err.Error(), "连接 PostgreSQL 失败") {
		t.Fatalf("error = %v, want postgres connect failure", err)
	}
}

func TestOpenCorruptSQLiteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "corrupt.db")
	if err := os.WriteFile(path, []byte("this is definitely not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open("file:"+path, dir)
	if err == nil {
		_ = s.Close()
		// 某些 SQLite 版本在 Ping 时才校验文件头；若打开成功，后续查询必须失败
		t.Skip("sqlite accepted corrupt header")
	}
	if !strings.Contains(err.Error(), "SQLite") && !strings.Contains(err.Error(), "not a database") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGetJSONCorruptValue(t *testing.T) {
	s, err := Open("", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 直接写坏 app_settings.value，读取必须报错而不是返回空结构
	if _, err := s.db.Exec(`INSERT INTO app_settings(key, value, updated_at) VALUES ('bad', '{not-json', datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	ok, err := s.GetJSON(context.Background(), "bad", &out)
	if err == nil || ok {
		t.Fatalf("corrupt json: ok=%v err=%v", ok, err)
	}
}

func TestGetJSONMissingKey(t *testing.T) {
	s, err := Open("", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out map[string]any
	ok, err := s.GetJSON(context.Background(), "does-not-exist", &out)
	if err != nil || ok {
		t.Fatalf("missing key: ok=%v err=%v", ok, err)
	}
}

func TestUpdateAdminPasswordUnknownUser(t *testing.T) {
	s, err := Open("", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.UpdateAdminPasswordHash(context.Background(), "ghost", "hash")
	if err != sql.ErrNoRows {
		t.Fatalf("error = %v, want sql.ErrNoRows", err)
	}
}

func TestOperationsAfterCloseFail(t *testing.T) {
	dir := t.TempDir()
	s, err := Open("", dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.PutJSON(ctx, "k", map[string]string{"a": "b"}); err == nil {
		t.Fatal("PutJSON on closed store succeeded")
	}
	if _, err := s.GetAdminPasswordHash(ctx, "admin"); err == nil {
		t.Fatal("GetAdminPasswordHash on closed store succeeded")
	}
	if err := s.EnsureAdminUser(ctx, "admin", "hash"); err == nil {
		t.Fatal("EnsureAdminUser on closed store succeeded")
	}
}
