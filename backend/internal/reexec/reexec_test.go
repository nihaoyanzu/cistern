package reexec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCanonicalAndClean(t *testing.T) {
	cases := map[string]string{
		"/usr/bin/cistern":             "/usr/bin/cistern",
		"/usr/bin/cistern.bak":         "/usr/bin/cistern",
		"/usr/bin/cistern.new":         "/usr/bin/cistern",
		"/usr/bin/cistern.bak.new":     "/usr/bin/cistern",
		"/usr/bin/cistern.new.bak":     "/usr/bin/cistern",
		" /usr/bin/cistern (deleted) ": "/usr/bin/cistern",
		"":                             "",
	}
	for in, want := range cases {
		if got := canonicalExe(in); got != want {
			t.Errorf("canonicalExe(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanReportedExe("/x (deleted)"); got != "/x" {
		t.Fatalf("cleanReportedExe = %q", got)
	}
}

func TestPathValidation(t *testing.T) {
	if err := Path(""); err == nil {
		t.Fatal("empty path accepted")
	}
	if err := Path("   "); err == nil {
		t.Fatal("blank path accepted")
	}
	if err := Path(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing binary accepted")
	}
}

func TestResolveCurrentProcess(t *testing.T) {
	exe, err := Resolve()
	if err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	st, err := os.Stat(exe)
	if err != nil || st.IsDir() {
		t.Fatalf("resolved exe %q not a file: %v", exe, err)
	}
	if strings.HasSuffix(exe, ".bak") || strings.HasSuffix(exe, ".new") {
		t.Fatalf("resolved to transient name %q", exe)
	}
	if got := InstallPath(exe + ".bak"); got != exe {
		t.Fatalf("InstallPath = %q, want %q", got, exe)
	}
}

func TestResolvePathPrefersExistingCanonical(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "cistern")
	if err := os.WriteFile(real, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 报告路径是 .bak，但正式路径存在：应返回正式路径
	got, err := resolvePath(real + ".bak")
	if err != nil || got != real {
		t.Fatalf("resolvePath(bak) = %q %v", got, err)
	}
	// 报告路径不存在时回退到真实进程路径（os.Args[0]）
	if got, err := resolvePath(filepath.Join(dir, "absent")); err != nil || got == "" {
		t.Fatalf("resolvePath(absent) = %q %v", got, err)
	}
}

func TestRestoreToCanonical(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.WriteFile(src, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := restoreToCanonical(src, ""); got != "" {
		t.Fatalf("empty canon = %q", got)
	}
	if got := restoreToCanonical("", src); got != "" {
		t.Fatalf("empty src = %q", got)
	}
	if got := restoreToCanonical(src, src); got != "" {
		t.Fatalf("same path = %q", got)
	}
	canon := filepath.Join(dir, "canon")
	if got := restoreToCanonical(src, canon); got != canon {
		t.Fatalf("restore = %q", got)
	}
	if _, err := os.Stat(canon); err != nil {
		t.Fatalf("canon not created: %v", err)
	}
	// 目标已存在时直接返回，不覆盖
	if err := os.WriteFile(src, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := restoreToCanonical(src, canon); got != canon {
		t.Fatalf("existing canon = %q", got)
	}
	data, _ := os.ReadFile(canon)
	if string(data) != "x" {
		t.Fatalf("existing canon overwritten: %q", data)
	}
	// 源不存在时失败
	if got := restoreToCanonical(filepath.Join(dir, "nope"), filepath.Join(dir, "c2")); got != "" {
		t.Fatalf("missing src restore = %q", got)
	}
}

func TestWriteReaderToFile(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "sub", "f")
	if err := writeReaderToFile(strings.NewReader("data"), dst); err != nil {
		t.Fatalf("write = %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "data" {
		t.Fatalf("content = %q %v", data, err)
	}
	if _, err := os.Stat(dst + ".reexec-restore"); !os.IsNotExist(err) {
		t.Fatal("temp file left behind")
	}
	// 读取失败时清理临时文件
	badDst := filepath.Join(dir, "bad")
	if err := writeReaderToFile(errReader{}, badDst); err == nil {
		t.Fatal("read error not propagated")
	}
	if _, err := os.Stat(badDst + ".reexec-restore"); !os.IsNotExist(err) {
		t.Fatal("temp file left after failure")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, os.ErrClosed }
