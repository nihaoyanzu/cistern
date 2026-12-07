package proxy

import (
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func TestHFMutableFileURL(t *testing.T) {
	if !hfMutableFileURL("https://hf.test/owner/repo/resolve/main/model.gguf") {
		t.Fatal("main must be mutable")
	}
	if hfMutableFileURL("https://hf.test/owner/repo/resolve/85a51187d937d87d799be9a10fa30732ee31432c/model.gguf") {
		t.Fatal("commit must be immutable")
	}
}

func TestHFMutableHitChecksCommit(t *testing.T) {
	entry := &cache.Entry{Size: 5, RepoCommit: "1111111111111111111111111111111111111111"}
	if hfRevisionMatches(entry, 5, `"current"`, "85a51187d937d87d799be9a10fa30732ee31432c") {
		t.Fatal("served an outdated mutable revision")
	}
	entry.RepoCommit = "85a51187d937d87d799be9a10fa30732ee31432c"
	if !hfRevisionMatches(entry, 5, `"current"`, "85a51187d937d87d799be9a10fa30732ee31432c") {
		t.Fatal("rejected current revision")
	}
}
