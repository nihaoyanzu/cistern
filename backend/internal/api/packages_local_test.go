package api

import "testing"

func TestHuggingFaceCommitIsNotListedAsVersion(t *testing.T) {
	versions := finalizeLocalVersions("huggingface", []string{"85a51187d937d87d799be9a10fa30732ee31432c", "main", "v1"})
	if len(versions) != 2 || versions[0] != "main" || versions[1] != "v1" {
		t.Fatalf("unexpected versions: %v", versions)
	}
}
