//go:build unix

package cache

import (
	"os"
	"syscall"
)

// fileAllocatedBytes 返回文件实际占用的磁盘字节数（st_blocks）。
// 与 st_size 不同：稀疏文件（只有部分区域真正写入）这里会明显偏小。
func fileAllocatedBytes(info os.FileInfo) (int64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, false
	}
	blocks := int64(st.Blocks)
	if blocks < 0 {
		return 0, false
	}
	return blocks * 512, true
}
