package huggingface

import (
	"strings"
	"testing"
)

func TestParseFileURL(t *testing.T) {
	cases := []struct {
		raw      string
		repoType string
		id       string
		rev      string
		file     string
		ok       bool
	}{
		{"/bert-base-uncased/resolve/main/config.json", "models", "bert-base-uncased", "main", "config.json", true},
		{"/google-bert/bert-base-uncased/resolve/main/pytorch_model.bin", "models", "google-bert/bert-base-uncased", "main", "pytorch_model.bin", true},
		{"https://hf-mirror.com/datasets/squad/resolve/main/dev.json", "datasets", "squad", "main", "dev.json", true},
		{"/owner/repo/resolve/0123abc/sub/dir/model.safetensors", "models", "owner/repo", "0123abc", "sub/dir/model.safetensors", true},
		{"/owner/repo/raw/main/a.txt", "models", "owner/repo", "main", "a.txt", true},
		// API / 索引路径不是文件下载地址
		{"/api/models/google-bert/bert-base-uncased/tree/main?recursive=true", "", "", "", "", false},
		{"/owner/repo", "", "", "", "", false},
		{"/owner/repo/resolve/main", "", "", "", "", false},
	}
	for _, tc := range cases {
		ref, file, ok := ParseFileURL(tc.raw)
		if ok != tc.ok {
			t.Fatalf("%s: ok = %v, want %v", tc.raw, ok, tc.ok)
		}
		if !ok {
			continue
		}
		if ref.RepoType != tc.repoType || ref.ID != tc.id || ref.Revision != tc.rev || file != tc.file {
			t.Fatalf("%s: got %+v file=%q", tc.raw, ref, file)
		}
	}
}

func TestEntryDigest(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	git := strings.Repeat("cd", 20)
	if d, ok := EntryDigest(TreeEntry{Type: "file", Path: "a", LFS: &TreeLFS{OID: sha}}); !ok || d != sha {
		t.Fatalf("lfs digest = %q %v", d, ok)
	}
	if d, ok := EntryDigest(TreeEntry{Type: "file", Path: "a", OID: sha}); !ok || d != sha {
		t.Fatalf("sha256 oid digest = %q %v", d, ok)
	}
	if d, ok := EntryDigest(TreeEntry{Type: "file", Path: "a", OID: git}); !ok || d != "git-sha1:"+git {
		t.Fatalf("git oid digest = %q %v", d, ok)
	}
	if _, ok := EntryDigest(TreeEntry{Type: "directory", Path: "d"}); ok {
		t.Fatal("directory should not carry a digest")
	}
	if _, ok := EntryDigest(TreeEntry{Type: "file", Path: "a", OID: "xyz"}); ok {
		t.Fatal("bogus oid accepted")
	}
}

func TestPinnedRevision(t *testing.T) {
	if !PinnedRevision(strings.Repeat("a1", 20)) || !PinnedRevision(strings.Repeat("b2", 32)) {
		t.Fatal("commit hashes should be pinned")
	}
	for _, m := range []string{"main", "refs/pr/1", "v1.0", ""} {
		if PinnedRevision(m) {
			t.Fatalf("%q treated as pinned", m)
		}
	}
}
