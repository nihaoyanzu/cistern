package version

import "testing"

func TestDefaultVersion(t *testing.T) {
	// 未注入 ldflags 时版本必须是可展示的非空值。
	if Version == "" {
		t.Fatal("Version is empty")
	}
}
