package gitsha1

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFileMatchesRealGitBlobID(t *testing.T) {
	// 已知向量：git hash-object 对 "hello world\n" 的输出
	path := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(path, []byte("hello world\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := File(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "3b18e512dba79e4c8300dd08aeb37f8e728b8dad"; got != want {
		t.Fatalf("git blob id = %s, want %s", got, want)
	}
	// 空文件
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = File(empty)
	if err != nil {
		t.Fatal(err)
	}
	if want := "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"; got != want {
		t.Fatalf("empty blob id = %s, want %s", got, want)
	}
}

func TestValid(t *testing.T) {
	if !Valid("3b18e512dba79e4c8300dd08aeb37f8e728b8dad") {
		t.Fatal("valid id rejected")
	}
	for _, bad := range []string{"", "3b18e5", "zz18e512dba79e4c8300dd08aeb37f8e728b8dad", "3b18e512dba79e4c8300dd08aeb37f8e728b8daa1"} {
		if Valid(bad) {
			t.Fatalf("accepted invalid id %q", bad)
		}
	}
}
