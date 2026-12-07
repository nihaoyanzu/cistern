package api

import "testing"

func TestHuggingFaceCommitIsNotListedAsVersion(t *testing.T) {
	versions := finalizeLocalVersions("huggingface", []string{"85a51187d937d87d799be9a10fa30732ee31432c", "main", "v1"})
	if len(versions) != 2 || versions[0] != "main" || versions[1] != "v1" {
		t.Fatalf("unexpected versions: %v", versions)
	}
}

func TestRankNameMatchesOrdersExactPrefixContains(t *testing.T) {
	names := []string{"torchvision", "torch", "pytorch", "torchaudio", "Meta-Torch", "extorch"}
	got := rankNameMatches(names, "torch")
	want := []string{"torch", "torchaudio", "torchvision", "Meta-Torch", "extorch", "pytorch"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestRankNameMatchesEmptyQueryFiltersNothing(t *testing.T) {
	got := rankNameMatches([]string{"b", "a"}, "  ")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("unexpected order: %v", got)
	}
}

func TestNpmVersionFromFilename(t *testing.T) {
	cases := map[string]string{
		"pkg-1.2.3.tgz":              "1.2.3",
		"@scope/pkg-1.2.3.tgz":       "1.2.3",
		"some-pack-name-0.0.1.tgz":   "0.0.1",
		"pkg-1.0.0-beta.1.tgz":       "1.0.0-beta.1",
		"pkg-2.0.0-rc.1+build.5.tgz": "2.0.0-rc.1+build.5",
		"next-15.0.0-canary.42.tgz":  "15.0.0-canary.42",
		"no-version-here.tgz":        "",
	}
	for in, want := range cases {
		if got := npmVersionFromFilename(in); got != want {
			t.Fatalf("npmVersionFromFilename(%q) = %q, want %q", in, got, want)
		}
	}
}
