package downloader

import (
	"encoding/json"
	"io"
	"os"
	"time"
)

// 交互式下载的半成品：数据文件 + 旁路 meta。
//
// meta 只记录「已经 fsync 过的长度」，而不是 st_size：
// 客户端断开、进程重启甚至掉电后，文件尾巴可能被内核写长但内容未落盘，
// 若直接按 st_size 续传，就会把一段不确定的数据当成有效前缀写进缓存。
// 每 64MiB 同步一次并更新 meta，把这种不确定性限制在一个区间内。
const (
	partialMetaSuffix = ".json"
	// 客户端 Range 起点比本地半成品超出一个分片以上时，改走区间透传，
	// 避免为了补齐中间的洞让客户端干等几百 MB/几 GB。
	partialResumeGapLimit = int64(64) << 20
)

// partialSyncEvery 每同步一次就把可信长度写进 meta。
// 用变量而非常量：测试需要把间隔调小。
var partialSyncEvery = int64(64) << 20

type partialMeta struct {
	Len         int64  `json:"len"`
	Size        int64  `json:"size,omitempty"`
	ETag        string `json:"etag,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	UpdatedAt   int64  `json:"updated_at"`
}

type partialFile struct {
	f        *os.File
	dataPath string
	metaPath string
	// Len 是可信前缀长度；Size <= 0 表示总长未知（不写 meta，无法跨请求续传）。
	Len         int64
	Size        int64
	ETag        string
	ContentType string
	synced      int64
	closed      bool
}

func (e *Engine) partialPaths(cacheKey string) (dataPath, metaPath string) {
	dataPath = e.cache.TempPath(cacheKey + ".stream")
	return dataPath, dataPath + partialMetaSuffix
}

func readPartialMeta(metaPath string) (partialMeta, bool) {
	var m partialMeta
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return m, false
	}
	if json.Unmarshal(raw, &m) != nil || m.Len <= 0 {
		return m, false
	}
	return m, true
}

// openPartial 打开可续传的半成品；没有可信进度时返回 (nil, nil)，调用方从头开始。
// 注意：这里刻意不重算历史前缀的摘要——38GB 文件读一遍可能要几分钟，
// 会让客户端在收到第一个字节前就触发 pip/httpx 的读超时。
// 续传完成后由 verifyAndRemember 整文件校验一次。
func openPartial(dataPath, metaPath string, wantSize int64, wantETag string) (*partialFile, error) {
	m, ok := readPartialMeta(metaPath)
	if !ok {
		// 没有 meta 的 .part 来源不明（崩溃残留 / 旧版本），不能当作可信前缀
		discardPartial(dataPath, metaPath)
		return nil, nil
	}
	if wantSize > 0 && m.Size > 0 && m.Size != wantSize {
		discardPartial(dataPath, metaPath)
		return nil, nil
	}
	if wantETag != "" && m.ETag != "" && m.ETag != wantETag {
		discardPartial(dataPath, metaPath)
		return nil, nil
	}
	f, err := os.OpenFile(dataPath, os.O_RDWR, 0o644)
	if err != nil {
		discardPartial(dataPath, metaPath)
		return nil, nil
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		discardPartial(dataPath, metaPath)
		return nil, nil
	}
	length := m.Len
	if st.Size() < length {
		// 文件被截断（外部清理/掉电），只能信文件里真实存在的部分
		length = st.Size()
	}
	if length <= 0 || (wantSize > 0 && length > wantSize) {
		_ = f.Close()
		discardPartial(dataPath, metaPath)
		return nil, nil
	}
	// 丢掉 meta 未覆盖的尾巴，保证前缀内容确定
	if err := f.Truncate(length); err != nil {
		_ = f.Close()
		discardPartial(dataPath, metaPath)
		return nil, nil
	}
	if _, err := f.Seek(length, io.SeekStart); err != nil {
		_ = f.Close()
		discardPartial(dataPath, metaPath)
		return nil, nil
	}
	size := m.Size
	if size <= 0 {
		size = wantSize
	}
	return &partialFile{
		f:           f,
		dataPath:    dataPath,
		metaPath:    metaPath,
		Len:         length,
		Size:        size,
		ETag:        m.ETag,
		ContentType: m.ContentType,
		synced:      length,
	}, nil
}

// Sync 把数据落盘后更新 meta。总长未知或已关闭时是 no-op。
func (p *partialFile) Sync(written int64) error {
	if p == nil || p.closed || p.Size <= 0 || written <= 0 {
		return nil
	}
	if err := p.f.Sync(); err != nil {
		return err
	}
	m := partialMeta{
		Len:         written,
		Size:        p.Size,
		ETag:        p.ETag,
		ContentType: p.ContentType,
		UpdatedAt:   time.Now().Unix(),
	}
	raw, err := json.Marshal(&m)
	if err != nil {
		return err
	}
	tmp := p.metaPath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p.metaPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	p.Len = written
	p.synced = written
	return nil
}

// MaybeSync 每 partialSyncEvery 落一次盘，兼顾掉电安全与写放大。
func (p *partialFile) MaybeSync(written int64) {
	if p == nil || p.closed || p.Size <= 0 {
		return
	}
	if written-p.synced < partialSyncEvery {
		return
	}
	_ = p.Sync(written)
}

func (p *partialFile) Close() error {
	if p == nil || p.closed {
		return nil
	}
	p.closed = true
	return p.f.Close()
}

// Discard 关闭并删除数据与 meta（内容已不可信，或进度小到不值得保留）。
func (p *partialFile) Discard() {
	if p == nil {
		return
	}
	_ = p.Close()
	discardPartial(p.dataPath, p.metaPath)
}

func (p *partialFile) RemoveMeta() {
	if p == nil {
		return
	}
	_ = os.Remove(p.metaPath)
}

func discardPartial(dataPath, metaPath string) {
	_ = os.Remove(dataPath)
	_ = os.Remove(metaPath)
	_ = os.Remove(metaPath + ".tmp")
}
