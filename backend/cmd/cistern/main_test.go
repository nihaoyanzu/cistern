package main

import (
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestLogPlatforms(t *testing.T) {
	log := zap.NewNop()
	logPlatforms(log, config.Config{})
	logPlatforms(log, config.Config{Platforms: map[string]config.PlatformConfig{
		"npm":   {Enabled: true},
		"pypi":  {Enabled: false},
		"maven": {Enabled: true},
	}})
}

func TestWarnObsoleteWebDir(t *testing.T) {
	t.Setenv("CISTERN_WEB_DIR", "")
	t.Setenv("MIRRORHUB_WEB_DIR", "")
	warnObsoleteWebDir(zap.NewNop())

	t.Setenv("MIRRORHUB_WEB_DIR", "/tmp/web")
	warnObsoleteWebDir(zap.NewNop())

	t.Setenv("CISTERN_WEB_DIR", "/tmp/web2")
	warnObsoleteWebDir(zap.NewNop())
}

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("CISTERN_TEST_DOTENV=loaded\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	os.Unsetenv("CISTERN_TEST_DOTENV")
	t.Cleanup(func() { os.Unsetenv("CISTERN_TEST_DOTENV") })

	loadDotEnv()
	if got := os.Getenv("CISTERN_TEST_DOTENV"); got != "loaded" {
		t.Fatalf("dotenv not loaded: %q", got)
	}
	// 再次调用应直接返回，不报错
	loadDotEnv()
}

func TestNewLogger(t *testing.T) {
	dir := t.TempDir()
	for _, level := range []string{"debug", "warn", "error", "info", "bogus", ""} {
		log, err := newLogger(level, dir)
		if err != nil {
			t.Fatalf("newLogger(%q) = %v", level, err)
		}
		if log == nil {
			t.Fatalf("newLogger(%q) returned nil", level)
		}
		log.Sync()
	}
	entries, err := os.ReadDir(filepath.Join(dir, "logs"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("log dir = %v %v", entries, err)
	}
	// 数据目录不可创建时返回错误
	parent := filepath.Join(dir, "file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newLogger("info", parent); err == nil {
		t.Fatal("expected error for file as data dir")
	}
}
