package pypi

import (
	"strings"
	"testing"
)

// 目标平台过滤是预取的核心用户功能（组织只想要自己平台的 wheel），逐平台核对。
func TestWheelMatchesPlatformMatrix(t *testing.T) {
	cases := []struct {
		filename string
		plat     string
		want     bool
	}{
		{"pkg-1.0-cp310-cp310-manylinux_2_17_x86_64.whl", "linux", true},
		{"pkg-1.0-cp310-cp310-manylinux_2_17_aarch64.whl", "linux", false},
		{"pkg-1.0-cp310-cp310-manylinux_2_17_aarch64.whl", "linux-arm", true},
		{"pkg-1.0-cp310-cp310-musllinux_1_1_x86_64.whl", "linux", true},
		{"pkg-1.0-cp310-cp310-linux_i686.whl", "linux", true},
		{"pkg-1.0-cp310-cp310-win_amd64.whl", "win32", true},
		{"pkg-1.0-cp310-cp310-win32.whl", "win32", true},
		{"pkg-1.0-cp310-cp310-win_arm64.whl", "win32", false},
		{"pkg-1.0-cp310-cp310-win_arm64.whl", "win-arm", true},
		{"pkg-1.0-cp310-cp310-macosx_10_9_x86_64.whl", "darwin", true},
		{"pkg-1.0-cp310-cp310-macosx_11_0_arm64.whl", "darwin", false},
		{"pkg-1.0-cp310-cp310-macosx_11_0_arm64.whl", "darwin-arm", true},
		{"pkg-1.0-cp310-cp310-macosx_10_9_universal2.whl", "darwin", true},
		{"pkg-1.0-cp310-cp310-macosx_10_9_universal2.whl", "darwin-arm", true},
		{"pkg-1.0-cp310-cp310-manylinux_2_17_x86_64.whl", "win32", false},
		{"pkg-1.0-cp310-cp310-win_amd64.whl", "linux", false},
		{"pkg-1.0-cp310-cp310-macosx_10_9_x86_64.whl", "linux-arm", false},
		{"pkg-1.0-py3-none-any.whl", "linux", false},
		{"pkg-1.0.tar.gz", "linux", false},
		{"pkg-1.0-cp310-cp310-manylinux_2_17_armv7l.whl", "linux-arm", true},
	}
	for _, tc := range cases {
		if got := wheelMatchesPlatform(tc.filename, tc.plat); got != tc.want {
			t.Errorf("wheelMatchesPlatform(%q, %q) = %v, want %v", tc.filename, tc.plat, got, tc.want)
		}
	}
	if !wheelMatchesAnyPlatform("pkg-1.0-cp310-cp310-manylinux_2_17_aarch64.whl", []string{"linux", "linux-arm"}) {
		t.Error("wheelMatchesAnyPlatform should match second platform")
	}
	if wheelMatchesAnyPlatform("pkg-1.0-cp310-cp310-manylinux_2_17_x86_64.whl", []string{"win32", "darwin"}) {
		t.Error("wheelMatchesAnyPlatform should not match")
	}
	if wheelMatchesAnyPlatform("pkg-1.0-py3-none-any.whl", nil) {
		t.Error("empty platform list should not match")
	}
}

func TestWheelPlatformHelpers(t *testing.T) {
	for _, fn := range []string{"x-aarch64.whl", "x-arm64.whl", "x-win_arm64.whl", "x-manylinux_2_17_armv7l.whl"} {
		if !wheelIsARM(fn) {
			t.Errorf("wheelIsARM(%q) = false", fn)
		}
	}
	for _, fn := range []string{"x-x86_64.whl", "x-win_amd64.whl", "x-universal2.whl"} {
		if wheelIsARM(fn) {
			t.Errorf("wheelIsARM(%q) = true", fn)
		}
	}
	if wheelIsLinuxFamily("x-win_amd64.whl") || wheelIsLinuxFamily("x-macosx_10_9.whl") || wheelIsLinuxFamily("x-darwin.whl") {
		t.Error("non-linux wheel classified as linux family")
	}
	if !wheelIsLinuxFamily("x-manylinux_2_17.whl") || !wheelIsLinuxFamily("x-musllinux_1_1.whl") || !wheelIsLinuxFamily("x-linux_i686.whl") {
		t.Error("linux wheel not classified as linux family")
	}
}

// pyproject.toml 粘贴解析：URL / VCS / 非法名必须进 skipped，且重复项去重。
func TestParseDependencyTextTOMLSkipAndDedupe(t *testing.T) {
	text := `[project]
dependencies = [
  "requests>=2.0",
  "requests>=2.0",
  "pkg @ https://example.com/pkg.whl",
  "git+https://github.com/org/repo.git",
  "not a valid spec!!",
  "@@@",
  "<html>",
]
`
	items, skipped := ParseDependencyText(text)
	if len(items) != 1 || items[0] != "requests>=2.0" {
		t.Fatalf("items = %v", items)
	}
	joined := strings.Join(skipped, "|")
	for _, want := range []string{"https://example.com/pkg.whl", "git+https://github.com/org/repo.git"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing skipped %q in %v", want, skipped)
		}
	}
	if len(skipped) < 4 {
		t.Errorf("skipped = %v, want invalid specs recorded", skipped)
	}
}

func TestAcceptTOMLSpecDirect(t *testing.T) {
	var items, skipped []string
	seen := map[string]struct{}{}
	acceptTOMLSpec("", &items, &skipped, seen)
	if len(items) != 0 || len(skipped) != 0 {
		t.Fatalf("empty spec produced items=%v skipped=%v", items, skipped)
	}
	acceptTOMLSpec("http://example.com/a.whl", &items, &skipped, seen)
	acceptTOMLSpec("git+ssh://git@example.com/a.git", &items, &skipped, seen)
	if len(items) != 0 || len(skipped) != 2 {
		t.Fatalf("url specs items=%v skipped=%v", items, skipped)
	}
	acceptTOMLSpec("numpy", &items, &skipped, seen)
	acceptTOMLSpec(" numpy ", &items, &skipped, seen)
	if len(items) != 1 || items[0] != "numpy" {
		t.Fatalf("dedupe failed: %v", items)
	}
}
