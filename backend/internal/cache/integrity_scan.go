package cache

import (
	"encoding/json"
	"fmt"
	"os"

	"go.etcd.io/bbolt"
)

// 旧版并行下载在取消/中断后会把「按完整长度预分配、但只写入了一部分」的文件当完整条目入库。
// 这类文件 st_size 正常、内容却大段是 0x00，靠长度校验永远发现不了；
// 这里用「实际占用块数」把空洞挖出来，启动时清掉让下次请求重新下载。
const (
	// 小于该值不做检查：小文件的预分配空洞没有排查价值，也容易误判
	sparseMinSize = int64(8) << 20
	// 实际占用不足逻辑大小的 1/4 视为残缺（真实案例只有 0.7% 和 3%）
	sparseMaxAllocatedNumerator   = 1
	sparseMaxAllocatedDenominator = 4
)

// SparseEntry 描述一个「逻辑长度正常、真实数据严重不足」的缓存条目。
type SparseEntry struct {
	Key       string `json:"key"`
	FilePath  string `json:"file_path"`
	SourceURL string `json:"source_url,omitempty"`
	Size      int64  `json:"size"`      // meta 记录 / st_size
	Allocated int64  `json:"allocated"` // 实际占用的磁盘字节
}

// VerifyFileAllocated 是入库前的最后一道防线：确认文件没有大段空洞。
// 并行下载按分片乱序 WriteAt，一旦某片没落盘（取消/崩溃/标记超前），
// 文件长度依然等于总长，只有实际占用块数能暴露缺口。
// 平台不支持（Windows）时返回 nil，退化为长度校验。
func VerifyFileAllocated(path string, want int64) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if want > 0 && info.Size() != want {
		return fmt.Errorf("size mismatch: got %d want %d", info.Size(), want)
	}
	if info.Size() < sparseMinSize {
		return nil
	}
	allocated, ok := fileAllocatedBytes(info)
	if !ok || allocated <= 0 {
		return nil
	}
	// 只拦「大段空洞」这种量级的残缺（与 detectSparseLocked 同一阈值），
	// 不能要求 allocated 必须贴近 size：btrfs/zfs 开启压缩后，合法文件的实际占用
	// 可能只有逻辑长度的一半甚至更少，用绝对阈值会把正常文件判成残缺、陷入反复重下。
	// 少一两个分片的情况由下载器的覆盖度校验（downloaded == size）负责。
	if allocated*sparseMaxAllocatedDenominator < info.Size()*sparseMaxAllocatedNumerator {
		return fmt.Errorf("incomplete file: %d bytes allocated of %d (missing %d)",
			allocated, info.Size(), info.Size()-allocated)
	}
	return nil
}

// DetectSparseEntries 找出内容残缺的条目（只读，不修改任何东西）。
func (m *Manager) DetectSparseEntries() ([]SparseEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.detectSparseLocked()
}

// PurgeSparseEntries 删除内容残缺的条目并返回被删清单。
// 这些条目的缺失字节从未下载过，无法本地修复，只能重新下载。
func (m *Manager) PurgeSparseEntries() ([]SparseEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	suspects, err := m.detectSparseLocked()
	if err != nil {
		return nil, err
	}
	purged := make([]SparseEntry, 0, len(suspects))
	for _, s := range suspects {
		if err := m.deleteLocked(s.Key); err != nil {
			continue
		}
		purged = append(purged, s)
	}
	if len(purged) > 0 {
		m.invalidateStatsLocked()
	}
	return purged, nil
}

func (m *Manager) detectSparseLocked() ([]SparseEntry, error) {
	var out []SparseEntry
	err := m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		return b.ForEach(func(k, v []byte) error {
			var e Entry
			if json.Unmarshal(v, &e) != nil || e.FilePath == "" || e.Size < sparseMinSize {
				return nil
			}
			info, err := os.Stat(e.FilePath)
			if err != nil {
				return nil // 文件已不存在，交给 PurgeIncomplete 处理
			}
			allocated, ok := fileAllocatedBytes(info)
			if !ok || allocated <= 0 {
				return nil
			}
			if allocated*sparseMaxAllocatedDenominator >= info.Size()*sparseMaxAllocatedNumerator {
				return nil
			}
			out = append(out, SparseEntry{
				Key:       e.Key,
				FilePath:  e.FilePath,
				SourceURL: e.SourceURL,
				Size:      info.Size(),
				Allocated: allocated,
			})
			return nil
		})
	})
	return out, err
}
