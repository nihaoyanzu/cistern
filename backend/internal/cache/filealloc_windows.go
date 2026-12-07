//go:build windows

package cache

import "os"

// fileAllocatedBytes 在 Windows 上无法直接取 st_blocks；
// 返回 false 让调用方跳过空洞检测（不做任何破坏性动作）。
func fileAllocatedBytes(os.FileInfo) (int64, bool) {
	return 0, false
}
