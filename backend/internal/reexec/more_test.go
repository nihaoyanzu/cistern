package reexec

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFakeExe(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fake-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestPathRejectsEmptyAndMissing(t *testing.T) {
	if err := Path("  "); err == nil {
		t.Fatal("empty path accepted")
	}
	if err := Path(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing executable accepted")
	}
	// 目录也不能作为可执行文件
	dir := t.TempDir()
	if err := Path(dir); err == nil {
		t.Fatal("directory accepted as executable")
	}
}

func TestResolvePathPrefersCanonicalOverDeletedMarker(t *testing.T) {
	dir := t.TempDir()
	canon := filepath.Join(dir, "app")
	writeFakeExe(t, canon)
	got, err := resolvePath(canon + " (deleted)")
	if err != nil {
		t.Fatal(err)
	}
	if got != canon {
		t.Fatalf("resolve = %q, want %q", got, canon)
	}
}

func TestResolvePathRestoresFromBak(t *testing.T) {
	dir := t.TempDir()
	// os.Args[0] 也是候选路径；测试里把它指向不存在的文件，才能走到 .bak 恢复分支
	oldArgs := os.Args
	os.Args = []string{filepath.Join(dir, "argv0-missing")}
	t.Cleanup(func() { os.Args = oldArgs })
	canon := filepath.Join(dir, "app")
	bak := canon + ".bak"
	writeFakeExe(t, bak)
	got, err := resolvePath(canon + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if got != canon {
		t.Fatalf("resolve = %q, want restored %q", got, canon)
	}
	if st, err := os.Stat(canon); err != nil || st.Size() == 0 {
		t.Fatalf("restored executable missing: %v", err)
	}
}

func TestResolvePathUsesNewSuffixCanonical(t *testing.T) {
	dir := t.TempDir()
	canon := filepath.Join(dir, "app")
	writeFakeExe(t, canon)
	got, err := resolvePath(canon + ".new")
	if err != nil {
		t.Fatal(err)
	}
	if got != canon {
		t.Fatalf("resolve = %q, want %q", got, canon)
	}
}

func TestRecoverFromProcSelfExe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procfs only")
	}
	dir := t.TempDir()
	canon := filepath.Join(dir, "restored-app")
	got := recoverFromProcSelfExe(canon)
	if got != canon {
		t.Fatalf("recover = %q, want %q", got, canon)
	}
	st, err := os.Stat(canon)
	if err != nil || st.Size() == 0 {
		t.Fatalf("restored file = %v %v", st, err)
	}
	// 空路径 / 已存在路径都不应复制
	if got := recoverFromProcSelfExe(""); got != "" {
		t.Fatalf("empty recover = %q", got)
	}
	if got := recoverFromProcSelfExe(canon); got != canon {
		t.Fatalf("existing recover = %q", got)
	}
}

func TestInstallPathAndCanonicalExe(t *testing.T) {
	cases := map[string]string{
		"/usr/local/bin/cistern":           "/usr/local/bin/cistern",
		"/usr/local/bin/cistern.bak":       "/usr/local/bin/cistern",
		"/usr/local/bin/cistern.new":       "/usr/local/bin/cistern",
		"/usr/local/bin/cistern.bak.bak":   "/usr/local/bin/cistern",
		"/usr/local/bin/cistern (deleted)": "/usr/local/bin/cistern",
	}
	for in, want := range cases {
		if got := InstallPath(in); got != want {
			t.Errorf("InstallPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWriteReaderToFileFailurePath(t *testing.T) {
	dir := t.TempDir()
	// 目标是目录：rename 到目录应失败
	target := filepath.Join(dir, "dir")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeReaderToFile(strings.NewReader("x"), target); err == nil {
		t.Fatal("write into directory succeeded")
	}
}
