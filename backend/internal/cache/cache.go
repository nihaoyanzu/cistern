package cache

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.etcd.io/bbolt"
	"golang.org/x/crypto/blake2b"

	"github.com/nihaoyanzu/cistern/internal/cachekey"
	"github.com/nihaoyanzu/cistern/internal/gitsha1"
	"github.com/nihaoyanzu/cistern/internal/store"
)

var (
	bucketMeta   = []byte("meta")
	bucketChunks = []byte("chunks")
)

type Entry struct {
	Key          string    `json:"key"`
	FilePath     string    `json:"file_path"`
	ContentType  string    `json:"content_type"`
	Size         int64     `json:"size"`
	CreatedAt    time.Time `json:"created_at"`
	LastAccess   time.Time `json:"last_access"`
	TTLSeconds   int       `json:"ttl_seconds"`
	SourceURL    string    `json:"source_url,omitempty"`
	Kind         string    `json:"kind,omitempty"` // index | package | metadata
	Digest       string    `json:"digest,omitempty"`
	ETag         string    `json:"etag,omitempty"`
	UpstreamETag string    `json:"upstream_etag,omitempty"` // 上游响应 ETag，用于条件请求续期
	// UpstreamDigest 上游声明的内容 sha256（HF 的 X-Linked-Etag / git LFS oid）。
	// 与 Digest 的区别：这是上游的断言、本地未重算，用于后续校验或排查，不作为可信摘要使用。
	UpstreamDigest string `json:"upstream_digest,omitempty"`
	RepoCommit     string `json:"repo_commit,omitempty"` // HF X-Repo-Commit，供 huggingface_hub 识别 Hub 端点
}

// Meta 写入缓存时的附加元数据
type Meta struct {
	SourceURL      string
	Kind           string
	Digest         string
	UpstreamETag   string // 上游响应 ETag，用于条件请求续期
	UpstreamDigest string // 上游声明的内容 sha256（本地未校验）
	RepoCommit     string // HF X-Repo-Commit
	// DigestTrusted 为 true 时表示调用方已校验 Digest（如流式边下边 hash），
	// Put 对已是 64 位 hex 的摘要不再整文件重读（大文件入库关键路径）。
	DigestTrusted bool
	DeleteEpoch   uint64
	GuardDelete   bool
}

type Stats struct {
	Entries          int              `json:"entries"`
	TotalSize        int64            `json:"total_size"`
	PendingSize      int64            `json:"pending_size,omitempty"` // 在飞 tmp_/staging，尚未写入 meta
	MaxSize          int64            `json:"max_size"`
	Hits             int64            `json:"hits"`
	Misses           int64            `json:"misses"`
	HitsByPlatform   map[string]int64 `json:"hits_by_platform,omitempty"`   // 各平台命中次数
	MissesByPlatform map[string]int64 `json:"misses_by_platform,omitempty"` // 各平台未命中次数
	UsageRatio       float64          `json:"usage_ratio"`
	DiskFreeBytes    int64            `json:"disk_free_bytes"`
	DiskFreeOK       bool             `json:"disk_free_ok"`
	WaterWarn        bool             `json:"water_warn"`
	WaterCrit        bool             `json:"water_crit"`
	ByPlatform       map[string]int64 `json:"by_platform,omitempty"` // 各平台已用字节
	// ExpiredSize 已过 TTL 但仍留在盘上的字节数（宽限窗口内可被续期）。
	// 超过宽限窗口后由后台 reaper 回收，这里只做可见性。
	ExpiredSize int64 `json:"expired_size,omitempty"`
}

type Manager struct {
	dir     string
	maxSize int64
	db      *bbolt.DB
	mu      sync.Mutex
	hit     hitCounters
	dirty   bool
	store   *store.Store
	stop    chan struct{}
	done    chan struct{}

	// clearing + writeWG：Clear 先置位再等在飞写入结束，避免删光后被并发 Put 写回。
	clearing bool
	writeWG  sync.WaitGroup

	layoutMigrate layoutMigrateStats
	digestIndex   map[string]map[string]struct{}
	deleteEpoch   map[string]uint64
	activeGuards  map[string]int

	// chunkBuf 暂存分片标记，攒批后一次事务落盘：38GB 文件约 7800 个分片，
	// 逐个 bbolt Update 就是 7800 次 fsync。
	chunkMu  sync.Mutex
	chunkBuf []ChunkMark

	// Stats 会被仪表盘高频轮询；磁盘余量与 tmp_* 扫描（ReadDir）缓存短时间。
	statsCache Stats
	statsAt    time.Time
}

var errCacheClearing = fmt.Errorf("cache clearing")

// HoldWrite 登记一次在飞写入（下载开始时调用）；Clear 会等待全部 ReleaseWrite。
func (m *Manager) HoldWrite() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.clearing {
		return errCacheClearing
	}
	m.writeWG.Add(1)
	return nil
}

// ReleaseWrite 与 HoldWrite 成对。
func (m *Manager) ReleaseWrite() {
	m.writeWG.Done()
}

type layoutMigrateStats struct {
	moved, skipped, missing, pruned int
}

// ObjectLayoutMigrateStats 返回启动时按平台分区迁移的结果（供日志）。
func (m *Manager) ObjectLayoutMigrateStats() (moved, skipped, missing, pruned int) {
	s := m.layoutMigrate
	return s.moved, s.skipped, s.missing, s.pruned
}

const (
	cacheCounterKey = "stats.cache"
	persistEvery    = 5 * time.Second
	// 中断下载遗留的 tmp_* 文件不占配额也不入库，运行期定期回收
	staleTempSweepEvery = 10 * time.Minute
	// 1 小时没动静的临时件就是死文件了；预分配已移除，残留大小即真实进度，不会白占满容量
	staleTempTTL = time.Hour
	// 分片标记攒批大小：一次事务写 N 条，崩溃最多重下 N 个分片
	chunkMarkBatch   = 64
	chunkMarkRetain  = 14 * 24 * time.Hour // 分片续传标记的硬保留期
	chunkPruneEvery  = time.Hour
	statsCacheTTL    = 2 * time.Second
	diskReserveBytes = int64(1) << 30
)

// 过期条目的回收策略。过期后不立刻删：主流程是「过期 → 条件请求 → 304 续期」，
// 立刻删会让每次过期都退化成整包回源；但也不能永久留着，否则过期冷数据会把
// 配额吃到上限（只靠 LRU 淘汰时才释放）。宽限期后由后台 reaper 删除。
var (
	reapEvery = 10 * time.Minute
	reapGrace = 24 * time.Hour
)

type cacheCounters struct {
	Hits             int64            `json:"hits"`
	Misses           int64            `json:"misses"`
	HitsByPlatform   map[string]int64 `json:"hits_by_platform,omitempty"`
	MissesByPlatform map[string]int64 `json:"misses_by_platform,omitempty"`
}

func New(dir string, maxSizeGB float64, st *store.Store) (*Manager, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dir, "meta.db")
	db, err := bbolt.Open(dbPath, 0o600, &bbolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		if errors.Is(err, bbolt.ErrTimeout) || strings.Contains(err.Error(), "timeout") {
			return nil, fmt.Errorf("打开缓存库超时（%s 可能被另一个 cistern 进程占用）: %w", dbPath, err)
		}
		return nil, err
	}
	err = db.Update(func(tx *bbolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists(bucketMeta); err != nil {
			return err
		}
		_, err := tx.CreateBucketIfNotExists(bucketChunks)
		return err
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if maxSizeGB <= 0 {
		maxSizeGB = 100
	}
	m := &Manager{
		dir:          dir,
		maxSize:      int64(maxSizeGB * float64(1024*1024*1024)),
		db:           db,
		store:        st,
		digestIndex:  map[string]map[string]struct{}{},
		deleteEpoch:  map[string]uint64{},
		activeGuards: map[string]int{},
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
	}
	moved, skipped, missing := m.migrateObjectLayout()
	pruned := m.pruneEmptyLegacyObjectDirs()
	m.layoutMigrate = layoutMigrateStats{
		moved: moved, skipped: skipped, missing: missing, pruned: pruned,
	}
	m.loadDigestIndex()
	m.loadCounters()
	go m.persistLoop()
	return m, nil
}

// SetMaxSizeGB 热更新容量上限（支持小数 GiB，便于水位测试）；超限时立即触发淘汰。
func (m *Manager) SetMaxSizeGB(gb float64) {
	if gb <= 0 {
		gb = 100
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.maxSize = int64(gb * float64(1024*1024*1024))
	if m.maxSize < 1 {
		m.maxSize = 1
	}
	_ = m.evictLocked()
}

func (m *Manager) loadCounters() {
	if m.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var c cacheCounters
	ok, err := m.store.GetJSON(ctx, cacheCounterKey, &c)
	if err != nil || !ok {
		return
	}
	m.mu.Lock()
	m.hit.load(c.Hits, c.Misses, c.HitsByPlatform, c.MissesByPlatform)
	m.mu.Unlock()
}

func (m *Manager) saveCounters() {
	if m.store == nil {
		return
	}
	m.mu.Lock()
	if !m.dirty {
		m.mu.Unlock()
		return
	}
	hits, misses, byHit, byMiss := m.hit.snapshot()
	c := cacheCounters{
		Hits:             hits,
		Misses:           misses,
		HitsByPlatform:   byHit,
		MissesByPlatform: byMiss,
	}
	m.dirty = false
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.store.PutJSON(ctx, cacheCounterKey, c)
}

func (m *Manager) persistLoop() {
	defer close(m.done)
	t := time.NewTicker(persistEvery)
	defer t.Stop()
	sweep := time.NewTicker(staleTempSweepEvery)
	defer sweep.Stop()
	maintain := time.NewTicker(chunkPruneEvery)
	defer maintain.Stop()
	reap := time.NewTicker(reapEvery)
	defer reap.Stop()
	// 启动时先扫一遍：进程停机期间过期的条目不用等到第一个 tick。
	_, _ = m.ReapExpired(reapGrace)
	for {
		select {
		case <-m.stop:
			m.mu.Lock()
			m.dirty = true
			m.mu.Unlock()
			m.saveCounters()
			return
		case <-reap.C:
			_, _ = m.ReapExpired(reapGrace)
		case <-maintain.C:
			m.pruneChunkMarks()
		case <-sweep.C:
			// 取消/失败的任务不会回收入库，中断的大文件临时件会一直占盘；
			// 只清理足够旧的文件，避免动到正在进行的下载
			_, _ = m.PurgeTempFilesOlderThan(staleTempTTL)
		case <-t.C:
			_ = m.FlushChunkMarks()
			m.saveCounters()
		}
	}
}

func (m *Manager) Close() error {
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
	<-m.done
	// persistLoop 已退出，这里同步把缓冲的分片标记写完，别把续传信息丢掉
	_ = m.FlushChunkMarks()
	return m.db.Close()
}

func KeyFromURL(url string) string {
	return cachekey.FromURL(url)
}

// sanitizePlatformDir 平台名作目录段；非法字符归 other，避免路径穿越。
func sanitizePlatformDir(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "" {
		return "other"
	}
	for _, c := range p {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return "other"
	}
	return p
}

func (m *Manager) objectKeySeg(key string) string {
	sk := safeCacheKey(key)
	if len(sk) < 2 {
		sk = sk + "__"
	}
	return sk
}

// filePath 按平台分区：objects/{platform}/{sk[:2]}/{sk}
func (m *Manager) filePath(key, platform string) string {
	sk := m.objectKeySeg(key)
	return filepath.Join(m.dir, "objects", sanitizePlatformDir(platform), sk[:2], sk)
}

// legacyFilePath 旧布局 objects/{sk[:2]}/{sk}（无平台段）。
func (m *Manager) legacyFilePath(key string) string {
	sk := m.objectKeySeg(key)
	return filepath.Join(m.dir, "objects", sk[:2], sk)
}

// migrateObjectLayout 将旧 objects 布局迁到按平台分区，并更新 Entry.FilePath。
func (m *Manager) migrateObjectLayout() (moved, skipped, missing int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var entries []Entry
	_ = m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		return b.ForEach(func(_, v []byte) error {
			var e Entry
			if json.Unmarshal(v, &e) == nil {
				entries = append(entries, e)
			}
			return nil
		})
	})

	for i := range entries {
		e := &entries[i]
		if e.Key == "" {
			missing++
			continue
		}
		plat := ClassifyPlatform(*e)
		newPath := m.filePath(e.Key, plat)

		if _, err := os.Stat(newPath); err == nil {
			if e.FilePath != newPath {
				e.FilePath = newPath
				_ = m.putMetaLocked(e)
			}
			skipped++
			continue
		}

		src := ""
		if e.FilePath != "" {
			if _, err := os.Stat(e.FilePath); err == nil {
				src = e.FilePath
			}
		}
		if src == "" {
			old := m.legacyFilePath(e.Key)
			if _, err := os.Stat(old); err == nil {
				src = old
			}
		}
		if src == "" {
			missing++
			continue
		}
		if src == newPath {
			if e.FilePath != newPath {
				e.FilePath = newPath
				_ = m.putMetaLocked(e)
			}
			skipped++
			continue
		}
		if err := os.MkdirAll(filepath.Dir(newPath), 0o755); err != nil {
			missing++
			continue
		}
		if err := moveFile(src, newPath); err != nil {
			missing++
			continue
		}
		e.FilePath = newPath
		_ = m.putMetaLocked(e)
		moved++
	}
	return moved, skipped, missing
}

// isLegacyShardDir 旧布局的两位 hex 分片目录（如 e1），不含平台名。
func isLegacyShardDir(name string) bool {
	if len(name) != 2 {
		return false
	}
	for i := 0; i < 2; i++ {
		c := name[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			continue
		}
		return false
	}
	return true
}

// pruneEmptyLegacyObjectDirs 删除迁移后留下的空 hex 分片目录，避免顶层看起来仍是旧布局。
func (m *Manager) pruneEmptyLegacyObjectDirs() int {
	objects := filepath.Join(m.dir, "objects")
	ents, err := os.ReadDir(objects)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() || !isLegacyShardDir(e.Name()) {
			continue
		}
		path := filepath.Join(objects, e.Name())
		if removeEmptyDirTree(path) {
			n++
		}
	}
	return n
}

// removeEmptyDirTree 若目录树内无文件则整棵删除；有文件则只清空子目录，返回是否删除了根。
func removeEmptyDirTree(dir string) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	empty := true
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if !removeEmptyDirTree(p) {
				empty = false
			}
			continue
		}
		empty = false
	}
	if !empty {
		return false
	}
	return os.Remove(dir) == nil
}

func (m *Manager) Get(key string, platformHint ...string) (*Entry, bool) {
	hint := ""
	if len(platformHint) > 0 {
		hint = platformHint[0]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var entry Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		v := b.Get([]byte(key))
		if v == nil {
			return fmt.Errorf("miss")
		}
		return json.Unmarshal(v, &entry)
	})
	if err != nil {
		m.hit.noteMiss(HitPlatform(hint, key, nil))
		m.dirty = true
		return nil, false
	}
	if strings.TrimSpace(entry.SourceURL) == "" || strings.TrimSpace(entry.Kind) == "" {
		_ = m.deleteLocked(key)
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, false
	}
	// TTL applies to configured packages and mutable Maven SNAPSHOTs as well as indexes.
	// Expired entries remain on disk for conditional revalidation or replacement.
	if ttl := effectiveEntryTTL(entry); ttl > 0 && time.Since(entry.CreatedAt) > time.Duration(ttl)*time.Second {
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, false
	}
	info, err := os.Stat(entry.FilePath)
	if err != nil {
		_ = m.deleteLocked(key)
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, false
	}
	// 零字节或元数据与磁盘实长不一致：删条回源，避免错误 Content-Length 挂死客户端
	if entry.Kind == "package" && (entry.Size <= 0 || info.Size() != entry.Size) {
		_ = m.deleteLocked(key)
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, false
	}
	now := time.Now()
	prevAccess := entry.LastAccess
	entry.LastAccess = now
	// 每次 HIT 同步写 bbolt 会把并发吞吐打成串行；LastAccess 最多约 30s 落盘一次（淘汰仍可用）
	if prevAccess.IsZero() || now.Sub(prevAccess) >= 30*time.Second {
		_ = m.putMetaLocked(&entry)
	}
	m.hit.noteHit(HitPlatform(hint, key, &entry))
	m.dirty = true
	return &entry, true
}

// Open 持锁校验后打开文件，降低 Get 与 Put/Delete 之间的 TOCTOU。
// 调用方必须 Close 返回的 *os.File。
func (m *Manager) Open(key string, platformHint ...string) (*Entry, *os.File, bool) {
	hint := ""
	if len(platformHint) > 0 {
		hint = platformHint[0]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var entry Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		v := b.Get([]byte(key))
		if v == nil {
			return fmt.Errorf("miss")
		}
		return json.Unmarshal(v, &entry)
	})
	if err != nil {
		m.hit.noteMiss(HitPlatform(hint, key, nil))
		m.dirty = true
		return nil, nil, false
	}
	if strings.TrimSpace(entry.SourceURL) == "" || strings.TrimSpace(entry.Kind) == "" {
		_ = m.deleteLocked(key)
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, nil, false
	}
	if ttl := effectiveEntryTTL(entry); ttl > 0 && time.Since(entry.CreatedAt) > time.Duration(ttl)*time.Second {
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, nil, false
	}
	info, err := os.Stat(entry.FilePath)
	if err != nil {
		_ = m.deleteLocked(key)
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, nil, false
	}
	if entry.Kind == "package" && (entry.Size <= 0 || info.Size() != entry.Size) {
		_ = m.deleteLocked(key)
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, nil, false
	}
	f, err := os.Open(entry.FilePath)
	if err != nil {
		_ = m.deleteLocked(key)
		m.hit.noteMiss(HitPlatform(hint, key, &entry))
		m.dirty = true
		return nil, nil, false
	}
	now := time.Now()
	prevAccess := entry.LastAccess
	entry.LastAccess = now
	if prevAccess.IsZero() || now.Sub(prevAccess) >= 30*time.Second {
		_ = m.putMetaLocked(&entry)
	}
	m.hit.noteHit(HitPlatform(hint, key, &entry))
	m.dirty = true
	cp := entry
	return &cp, f, true
}

func effectiveEntryTTL(entry Entry) int {
	ttl := entry.TTLSeconds
	if entry.Kind == "package" && ClassifyPlatform(entry) == "maven" && strings.Contains(strings.ToUpper(entry.SourceURL), "-SNAPSHOT/") {
		if ttl <= 0 || ttl > 300 {
			return 300
		}
	}
	return ttl
}

// GetStale 返回过期但物理文件仍存在的条目，不检查 TTL、不删除、不更新 LastAccess。
// 用于 revalidation 场景：拿到旧 entry 的 UpstreamETag 向上游发条件请求。
func (m *Manager) GetStale(key string) (*Entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var entry Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		v := b.Get([]byte(key))
		if v == nil {
			return fmt.Errorf("miss")
		}
		return json.Unmarshal(v, &entry)
	})
	if err != nil {
		return nil, false
	}
	if strings.TrimSpace(entry.SourceURL) == "" || strings.TrimSpace(entry.Kind) == "" {
		return nil, false
	}
	if _, err := os.Stat(entry.FilePath); err != nil {
		return nil, false
	}
	return &entry, true
}

// GetRaw returns metadata even when its file is missing; intended for cleanup.
func (m *Manager) GetRaw(key string) (*Entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var entry Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		value := tx.Bucket(bucketMeta).Get([]byte(key))
		if value == nil {
			return fmt.Errorf("miss")
		}
		return json.Unmarshal(value, &entry)
	})
	return &entry, err == nil
}

// OpenStale 与 GetStale 同等语义（忽略 TTL），但在持锁下打开文件，降低 TOCTOU。
// 调用方必须 Close 返回的 *os.File。不计命中统计。
func (m *Manager) OpenStale(key string) (*Entry, *os.File, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var entry Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		v := b.Get([]byte(key))
		if v == nil {
			return fmt.Errorf("miss")
		}
		return json.Unmarshal(v, &entry)
	})
	if err != nil {
		return nil, nil, false
	}
	if strings.TrimSpace(entry.SourceURL) == "" || strings.TrimSpace(entry.Kind) == "" {
		return nil, nil, false
	}
	f, err := os.Open(entry.FilePath)
	if err != nil {
		return nil, nil, false
	}
	cp := entry
	return &cp, f, true
}

// ReadAll 持锁 Open 后读完整文件（适合索引/元数据等小对象），避免 Get+ReadFile TOCTOU。
func (m *Manager) ReadAll(key string, platformHint ...string) (*Entry, []byte, bool) {
	ent, f, ok := m.Open(key, platformHint...)
	if !ok {
		return nil, nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, nil, false
	}
	return ent, data, true
}

// ReadAllStale 持锁 OpenStale 后读完整文件。
func (m *Manager) ReadAllStale(key string) (*Entry, []byte, bool) {
	ent, f, ok := m.OpenStale(key)
	if !ok {
		return nil, nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, nil, false
	}
	return ent, data, true
}

// RenewTTL 更新条目的 CreatedAt、TTLSeconds 和 LastAccess（不改文件），实现条件请求续期。
func (m *Manager) RenewTTL(key string, ttlSeconds int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var entry Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		v := b.Get([]byte(key))
		if v == nil {
			return fmt.Errorf("miss")
		}
		return json.Unmarshal(v, &entry)
	})
	if err != nil {
		return err
	}
	entry.CreatedAt = time.Now()
	entry.LastAccess = time.Now()
	entry.TTLSeconds = ttlSeconds
	return m.putMetaLocked(&entry)
}

// SetRepoCommit 回写 HF X-Repo-Commit（旧条目补头，不改文件）。
func (m *Manager) SetRepoCommit(key, commit string) error {
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return fmt.Errorf("empty repo commit")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var entry Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		v := b.Get([]byte(key))
		if v == nil {
			return fmt.Errorf("miss")
		}
		return json.Unmarshal(v, &entry)
	})
	if err != nil {
		return err
	}
	if entry.RepoCommit == commit {
		return nil
	}
	entry.RepoCommit = commit
	entry.LastAccess = time.Now()
	return m.putMetaLocked(&entry)
}

// SetDigest 回填校验通过的条目摘要（只用于补全缺失的 sha256，不覆盖已有值）。
// 有了入库摘要，之后的命中校验与跨源复用就不必再依赖索引或上次扫描结果。
func (m *Manager) SetDigest(key, digest string) error {
	digest = strings.ToLower(strings.TrimSpace(digest))
	if trustedDigestHex(digest) == "" {
		return fmt.Errorf("invalid sha256 digest")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var entry Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		v := b.Get([]byte(key))
		if v == nil {
			return fmt.Errorf("miss")
		}
		return json.Unmarshal(v, &entry)
	})
	if err != nil {
		return err
	}
	if entry.Digest != "" {
		return nil
	}
	entry.Digest = digest
	return m.putMetaLocked(&entry)
}

func (m *Manager) Put(key, srcPath, contentType string, ttlSeconds int, meta Meta) (*Entry, error) {
	if strings.TrimSpace(meta.SourceURL) == "" || strings.TrimSpace(meta.Kind) == "" {
		return nil, fmt.Errorf("cache meta requires source_url and kind")
	}
	// 自身占写租约（下载路径还会再 Hold 一层，Clear 等两层都结束）
	if err := m.HoldWrite(); err != nil {
		_ = os.Remove(srcPath)
		return nil, err
	}
	defer m.ReleaseWrite()

	// 入库摘要统一为 sha256 hex；npm SRI（sha512-/sha256-）先校验再换算，避免 Put 把 SRI 当 hex 比对失败。
	digestHex := ""
	if strings.TrimSpace(meta.Digest) != "" {
		if meta.DigestTrusted {
			if d := trustedDigestHex(meta.Digest); d != "" {
				digestHex = d
			} else {
				sum, err := verifyAndNormalizeDigest(srcPath, meta.Digest)
				if err != nil {
					_ = os.Remove(srcPath)
					return nil, err
				}
				digestHex = sum
			}
		} else {
			sum, err := verifyAndNormalizeDigest(srcPath, meta.Digest)
			if err != nil {
				_ = os.Remove(srcPath)
				return nil, err
			}
			digestHex = sum
		}
	}

	plat := ClassifyPlatform(Entry{Key: key, SourceURL: meta.SourceURL, Kind: meta.Kind})
	dst := m.filePath(key, plat)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return nil, err
	}
	// 锁外完成大文件 move：先落到旁路临时名再 rename 覆盖，缩短持锁时间
	staging := dst + ".put-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := moveFile(srcPath, staging); err != nil {
		return nil, err
	}
	info, err := os.Stat(staging)
	if err != nil {
		_ = os.Remove(staging)
		return nil, err
	}
	kind := strings.TrimSpace(meta.Kind)
	if kind == "" {
		kind = "package"
	}
	if kind == "package" && info.Size() <= 0 {
		_ = os.Remove(staging)
		return nil, fmt.Errorf("refuse to cache zero-size package")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.clearing {
		_ = os.Remove(staging)
		return nil, errCacheClearing
	}
	if meta.GuardDelete && m.deleteEpoch[key] != meta.DeleteEpoch {
		_ = os.Remove(staging)
		return nil, fmt.Errorf("cache entry was deleted during download")
	}

	_ = os.Remove(dst)
	if err := os.Rename(staging, dst); err != nil {
		// rename 失败则拷贝兜底
		if copyErr := moveFile(staging, dst); copyErr != nil {
			_ = os.Remove(staging)
			return nil, copyErr
		}
	}
	info, err = os.Stat(dst)
	if err != nil {
		return nil, err
	}
	etag := ""
	upstreamDigest := storedUpstreamDigest(meta.UpstreamDigest)
	switch {
	case strings.HasPrefix(upstreamDigest, "git-sha1:"):
		// HF 非 LFS 文件：客户端（huggingface_hub）拿 ETag 与 git blob 对象 ID 比对，
		// 必须回这个值；用 sha256 会被判成远端内容变了，导致每次重复下载。
		etag = `"` + strings.TrimPrefix(upstreamDigest, "git-sha1:") + `"`
	case digestHex != "":
		etag = `"` + digestHex + `"`
	case trustedDigestHex(meta.UpstreamDigest) != "":
		// 上游声明的内容摘要（HF git LFS oid）：作为强校验器下发，
		// 客户端（如 huggingface_hub）可据此判定本地副本无需重下。
		etag = `"` + trustedDigestHex(meta.UpstreamDigest) + `"`
	default:
		etag = fmt.Sprintf(`W/"%d-%d"`, info.Size(), time.Now().Unix())
	}
	entry := &Entry{
		Key:            key,
		FilePath:       dst,
		ContentType:    contentType,
		Size:           info.Size(),
		CreatedAt:      time.Now(),
		LastAccess:     time.Now(),
		TTLSeconds:     ttlSeconds,
		SourceURL:      meta.SourceURL,
		Kind:           kind,
		Digest:         digestHex,
		ETag:           etag,
		UpstreamETag:   meta.UpstreamETag,
		UpstreamDigest: storedUpstreamDigest(meta.UpstreamDigest),
		RepoCommit:     meta.RepoCommit,
	}
	if err := m.putMetaLocked(entry); err != nil {
		return nil, err
	}
	m.invalidateStatsLocked()
	// 刚写入的条目禁止被同一次淘汰删掉（单文件接近/超过配额时尤甚）
	_ = m.evictLocked(entry.Key)
	return entry, nil
}

// moveFile 优先 rename，跨设备失败则流式拷贝（避免整文件读入内存）
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dst)
		return closeErr
	}
	_ = os.Remove(src)
	return nil
}

func (m *Manager) PutBytes(key string, body []byte, contentType string, ttlSeconds int, meta Meta) (*Entry, error) {
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return nil, err
	}
	// 先占写租约再建临时文件：否则 Clear 在「创建 tmp」与「Put 持租约」之间
	// 的窗口里会 PurgeTempFiles 删掉它，导致随后的 Put 报 no such file。
	if err := m.HoldWrite(); err != nil {
		return nil, err
	}
	defer m.ReleaseWrite()

	// 每写一个请求独占临时文件：固定 tmp_<key> 在并发 PutBytes 同一 key 时会被
	// 另一个 writer rename 走，导致后续 open/stat 失败（曾出现 no such file）。
	f, err := os.CreateTemp(m.dir, "tmp_"+safeCacheKey(key)+"_")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	_ = f.Chmod(0o644)
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	defer os.Remove(tmp)
	return m.Put(key, tmp, contentType, ttlSeconds, meta)
}

// safeCacheKey 将任意 cache key 映射为固定 hex 路径段（与宿主机文件系统无关）。
func safeCacheKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

func (m *Manager) TempPath(key string) string {
	return filepath.Join(m.dir, "tmp_"+safeCacheKey(key)+".part")
}

func (m *Manager) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deleteLocked(key)
}

// DeleteRequested invalidates downloads that started before the explicit deletion.
func (m *Manager) DeleteRequested(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeGuards[key] > 0 {
		m.deleteEpoch[key]++
	}
	return m.deleteLocked(key)
}

func (m *Manager) BeginGuardedWrite(key string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeGuards[key]++
	return m.deleteEpoch[key]
}

func (m *Manager) EndGuardedWrite(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeGuards[key]--
	if m.activeGuards[key] <= 0 {
		delete(m.activeGuards, key)
		delete(m.deleteEpoch, key)
	}
}

// DeleteIfCreatedAt prevents a stale verification report from deleting a replacement.
func (m *Manager) DeleteIfCreatedAt(key string, createdAt time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var current Entry
	err := m.db.View(func(tx *bbolt.Tx) error {
		value := tx.Bucket(bucketMeta).Get([]byte(key))
		if value == nil {
			return nil
		}
		return json.Unmarshal(value, &current)
	})
	if err != nil || current.Key == "" || !current.CreatedAt.Equal(createdAt) {
		return false, err
	}
	if m.activeGuards[key] > 0 {
		m.deleteEpoch[key]++
	}
	return true, m.deleteLocked(key)
}

// Clear 清空缓存。abortInflight 在 clearing=true 之后、Wait 之前调用（用于取消已 Bind 的下载），
// 避免「先取消再置 clearing」窗口内新 HoldWrite 拖住 Wait。
func (m *Manager) Clear(abortInflight func()) error {
	m.mu.Lock()
	m.clearing = true
	m.mu.Unlock()

	if abortInflight != nil {
		abortInflight()
	}
	// 在飞写入会因 ctx 取消尽快 ReleaseWrite；新 HoldWrite 已因 clearing 失败
	m.writeWG.Wait()

	m.mu.Lock()
	var keys []string
	_ = m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		return b.ForEach(func(k, _ []byte) error {
			keys = append(keys, string(k))
			return nil
		})
	})
	for _, k := range keys {
		_ = m.deleteLocked(k)
	}
	// 清空分片续传标记，避免「条目已删但 chunks 仍在」导致错误 resume
	_ = m.db.Update(func(tx *bbolt.Tx) error {
		if err := tx.DeleteBucket(bucketChunks); err != nil && err != bbolt.ErrBucketNotFound {
			return err
		}
		_, err := tx.CreateBucketIfNotExists(bucketChunks)
		return err
	})
	m.hit.clear()
	m.dirty = true
	m.mu.Unlock()

	// clearing 仍为 true：禁止新 HoldWrite，期间清临时文件
	_, _ = m.PurgeTempFiles()

	m.mu.Lock()
	m.clearing = false
	m.mu.Unlock()
	return nil
}

func (m *Manager) Stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	// 仪表盘每 2 秒轮询一次，而这里要全桶 json.Unmarshal + 扫 tmp_*（ReadDir）+ statfs；
	// 短时间内复用上次结果，命中计数仍取实时值，条目变化时 invalidateStatsLocked 会失效缓存。
	if !m.statsAt.IsZero() && time.Since(m.statsAt) < statsCacheTTL {
		out := m.statsCache
		hits, misses, byHit, byMiss := m.hit.snapshot()
		out.Hits, out.Misses = hits, misses
		out.HitsByPlatform = byHit
		out.MissesByPlatform = byMiss
		out.MaxSize = m.maxSize
		used := out.TotalSize + out.PendingSize
		out.UsageRatio = 0
		if m.maxSize > 0 {
			out.UsageRatio = float64(used) / float64(m.maxSize)
		}
		out.WaterWarn = out.UsageRatio >= 0.80
		out.WaterCrit = out.UsageRatio >= 0.92
		return out
	}
	var total, expired int64
	var n int
	byPlat := map[string]int64{}
	now := time.Now()
	_ = m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		return b.ForEach(func(_, v []byte) error {
			var e Entry
			if json.Unmarshal(v, &e) == nil {
				total += e.Size
				n++
				if ttl := effectiveEntryTTL(e); ttl > 0 && now.Sub(e.CreatedAt) > time.Duration(ttl)*time.Second {
					expired += e.Size
				}
				p := ClassifyPlatform(e)
				byPlat[p] += e.Size
			}
			return nil
		})
	})
	// 大文件流式下载期间数据在 tmp_*，Put 完成前 meta 为空；计入 pending 避免统计「空白」
	pending := m.pendingBytesUnlocked()
	used := total + pending
	ratio := 0.0
	if m.maxSize > 0 {
		ratio = float64(used) / float64(m.maxSize)
	}
	hits, misses, byHit, byMiss := m.hit.snapshot()
	free, ok := diskFreeFn(m.dir)
	st := Stats{
		Entries:          n,
		TotalSize:        total,
		PendingSize:      pending,
		MaxSize:          m.maxSize,
		Hits:             hits,
		Misses:           misses,
		HitsByPlatform:   byHit,
		MissesByPlatform: byMiss,
		UsageRatio:       ratio,
		DiskFreeBytes:    free,
		DiskFreeOK:       ok,
		WaterWarn:        ratio >= 0.80,
		WaterCrit:        ratio >= 0.92,
		ByPlatform:       byPlat,
		ExpiredSize:      expired,
	}
	m.statsCache = st
	m.statsAt = time.Now()
	return st
}

// invalidateStatsLocked 条目增删后让 Stats 缓存立即失效（调用方已持 m.mu）。
func (m *Manager) invalidateStatsLocked() {
	m.statsAt = time.Time{}
}

// diskFreeFn 便于测试替换（生产代码始终用 diskFreeBytes）。
var diskFreeFn = diskFreeBytes

// SpaceError 表示本地磁盘余量不足。
type SpaceError struct {
	Need int64
	Free int64
}

func (e *SpaceError) Error() string {
	return fmt.Sprintf("insufficient disk space: need %s, free %s", fmtBytes(e.Need), fmtBytes(e.Free))
}

// EnsureSpace 在写入前校验磁盘余量：写满盘再失败等于白下载几个小时。
// 预留量随需求增长并按 1GiB 封顶，避免小文件被大文件的余量策略误伤。
// 不预留并发任务的份额（多个任务同时通过检查是可能的），只挡住明显放不下的情况。
func (m *Manager) EnsureSpace(need int64) error {
	if need <= 0 {
		return nil
	}
	free, ok := diskFreeFn(m.dir)
	if !ok {
		return nil
	}
	reserve := need / 4
	if reserve > diskReserveBytes {
		reserve = diskReserveBytes
	}
	if free < need+reserve {
		return &SpaceError{Need: need, Free: free}
	}
	return nil
}

func fmtBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// pendingBytesUnlocked 统计缓存根目录下在飞临时文件（调用方已持 m.mu 或可接受竞态）。
func (m *Manager) pendingBytesUnlocked() int64 {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return 0
	}
	var n int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "tmp_") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		n += info.Size()
	}
	return n
}

// AllowPrefetchWrite 磁盘/容量临界时拒绝预取写入
func (m *Manager) AllowPrefetchWrite() error {
	st := m.Stats()
	if st.WaterCrit {
		return fmt.Errorf("cache water critical (usage=%.1f%%)", st.UsageRatio*100)
	}
	if st.DiskFreeOK && st.DiskFreeBytes < 1<<30 {
		return fmt.Errorf("disk free too low: %d bytes", st.DiskFreeBytes)
	}
	return nil
}

// List 返回全部缓存条目（按最近访问倒序）
func (m *Manager) List() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Entry
	_ = m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		return b.ForEach(func(_, v []byte) error {
			var e Entry
			if json.Unmarshal(v, &e) == nil {
				out = append(out, e)
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool {
		return out[i].LastAccess.After(out[j].LastAccess)
	})
	return out
}

func (m *Manager) loadDigestIndex() {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.db.View(func(tx *bbolt.Tx) error {
		return tx.Bucket(bucketMeta).ForEach(func(_, value []byte) error {
			var entry Entry
			if json.Unmarshal(value, &entry) == nil {
				m.addDigestKeyLocked(entry.Digest, entry.Key)
			}
			return nil
		})
	})
}

func (m *Manager) addDigestKeyLocked(digest, key string) {
	if len(digest) != 64 || key == "" {
		return
	}
	digest = strings.ToLower(digest)
	if m.digestIndex[digest] == nil {
		m.digestIndex[digest] = map[string]struct{}{}
	}
	m.digestIndex[digest][key] = struct{}{}
}

func (m *Manager) removeDigestKeyLocked(digest, key string) {
	digest = strings.ToLower(digest)
	delete(m.digestIndex[digest], key)
	if len(m.digestIndex[digest]) == 0 {
		delete(m.digestIndex, digest)
	}
}

// FindByDigest returns a small candidate set without sorting the whole cache.
func (m *Manager) FindByDigest(digest string) []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var entries []Entry
	keys := m.digestIndex[strings.ToLower(digest)]
	_ = m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		for key := range keys {
			if value := b.Get([]byte(key)); value != nil {
				var entry Entry
				if json.Unmarshal(value, &entry) == nil {
					entries = append(entries, entry)
				}
			}
		}
		return nil
	})
	return entries
}

// PurgeIncomplete 删除缺少 SourceURL 或 Kind 的旧缓存条目及其文件。
func (m *Manager) PurgeIncomplete() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var keys []string
	_ = m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		return b.ForEach(func(k, v []byte) error {
			var e Entry
			if json.Unmarshal(v, &e) != nil {
				keys = append(keys, string(k))
				return nil
			}
			if strings.TrimSpace(e.SourceURL) == "" || strings.TrimSpace(e.Kind) == "" {
				keys = append(keys, e.Key)
				if e.Key == "" {
					keys[len(keys)-1] = string(k)
				}
			}
			return nil
		})
	})
	for _, key := range keys {
		if err := m.deleteLocked(key); err != nil {
			return 0, err
		}
	}
	return len(keys), nil
}

// PurgeTempFiles 清理缓存目录下孤儿临时文件（tmp_*）
func (m *Manager) PurgeTempFiles() (int, error) {
	return m.purgeTempFiles(func(os.FileInfo) bool { return true })
}

// PurgeTempFilesOlderThan 只清理 mtime 早于 ttl 的临时文件，避免误删正在写入的大文件。
func (m *Manager) PurgeTempFilesOlderThan(ttl time.Duration) (int, error) {
	cutoff := time.Now().Add(-ttl)
	return m.purgeTempFiles(func(info os.FileInfo) bool { return info.ModTime().Before(cutoff) })
}

func (m *Manager) purgeTempFiles(shouldRemove func(os.FileInfo) bool) (int, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "tmp_") {
			continue
		}
		info, statErr := e.Info()
		if statErr != nil || !shouldRemove(info) {
			continue
		}
		if err := os.Remove(filepath.Join(m.dir, name)); err == nil {
			n++
		}
	}
	return n, nil
}

type ChunkMark struct {
	URL       string    `json:"url"`
	TotalSize int64     `json:"total_size"`
	ETag      string    `json:"etag,omitempty"`
	Start     int64     `json:"start"`
	End       int64     `json:"end"`
	UpdatedAt time.Time `json:"updated_at"`
}

// MarkChunks 记录已完成的分片。写入先进内存缓冲，攒够 chunkMarkBatch 再落盘；
// 缓冲丢失只会导致崩溃后多下几个分片，不影响正确性，但能省掉每个分片一次 fsync。
func (m *Manager) MarkChunks(url string, totalSize int64, etag string, ranges [][2]int64) error {
	now := time.Now()
	m.chunkMu.Lock()
	for _, r := range ranges {
		m.chunkBuf = append(m.chunkBuf, ChunkMark{
			URL: url, TotalSize: totalSize, ETag: etag, Start: r[0], End: r[1], UpdatedAt: now,
		})
	}
	if len(m.chunkBuf) < chunkMarkBatch {
		m.chunkMu.Unlock()
		return nil
	}
	batch := m.chunkBuf
	m.chunkBuf = nil
	m.chunkMu.Unlock()
	return m.flushChunkMarks(batch)
}

// FlushChunkMarks 立即落盘缓冲区内的分片标记。
func (m *Manager) FlushChunkMarks() error {
	m.chunkMu.Lock()
	batch := m.chunkBuf
	m.chunkBuf = nil
	m.chunkMu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	return m.flushChunkMarks(batch)
}

// flushChunkMarks 单事务写多条。chunkMu 与 m.mu 不嵌套，避免与 ClearChunks 交叉死锁。
func (m *Manager) flushChunkMarks(marks []ChunkMark) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketChunks)
		for _, mark := range marks {
			data, err := json.Marshal(mark)
			if err != nil {
				return err
			}
			if err := b.Put(chunkKey(mark.URL, mark.Start, mark.End), data); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *Manager) GetChunks(url string, totalSize int64, etag string, ttlHours int) [][2]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out [][2]int64
	cutoff := time.Now().Add(-time.Duration(ttlHours) * time.Hour)
	prefix := chunkURLPrefix(url)
	_ = m.db.View(func(tx *bbolt.Tx) error {
		c := tx.Bucket(bucketChunks).Cursor()
		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			var mark ChunkMark
			if json.Unmarshal(v, &mark) != nil {
				continue
			}
			if etag == "" || mark.ETag != etag || mark.TotalSize != totalSize {
				continue
			}
			if mark.UpdatedAt.Before(cutoff) {
				continue
			}
			out = append(out, [2]int64{mark.Start, mark.End})
		}
		return nil
	})
	return out
}

func (m *Manager) ClearChunks(url string) error {
	// 先丢弃内存里该 URL 的待写标记，否则它们可能在删除后又被 flush 写回去。
	m.chunkMu.Lock()
	if len(m.chunkBuf) > 0 {
		kept := m.chunkBuf[:0]
		for _, mark := range m.chunkBuf {
			if mark.URL != url {
				kept = append(kept, mark)
			}
		}
		m.chunkBuf = kept
	}
	m.chunkMu.Unlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	return m.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketChunks)
		prefix := chunkURLPrefix(url)
		var keys [][]byte
		c := b.Cursor()
		// 前缀对齐后只扫这一个 URL 的分片，不再全桶遍历
		for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
			keys = append(keys, append([]byte{}, k...))
		}
		for _, k := range keys {
			_ = b.Delete(k)
		}
		return nil
	})
}

// pruneChunkMarks 清理过期分片标记，以及旧键格式（无前缀，无法被前缀查找命中）的残留。
func (m *Manager) pruneChunkMarks() {
	cutoff := time.Now().Add(-chunkMarkRetain)
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketChunks)
		var keys [][]byte
		_ = b.ForEach(func(k, v []byte) error {
			if !bytes.ContainsRune(k, ':') {
				keys = append(keys, append([]byte{}, k...))
				return nil
			}
			var mark ChunkMark
			if json.Unmarshal(v, &mark) != nil || mark.UpdatedAt.Before(cutoff) {
				keys = append(keys, append([]byte{}, k...))
			}
			return nil
		})
		for _, k := range keys {
			_ = b.Delete(k)
		}
		return nil
	})
}

// chunkURLPrefix 以 URL 哈希为前缀，使同一 URL 的分片在桶内连续，查找/删除都只需前缀扫描。
func chunkURLPrefix(url string) []byte {
	sum := sha256.Sum256([]byte(url))
	return []byte(hex.EncodeToString(sum[:12]) + ":")
}

func chunkKey(url string, start, end int64) []byte {
	key := make([]byte, 0, 24+1+41)
	key = append(key, chunkURLPrefix(url)...)
	key = strconv.AppendInt(key, start, 10)
	key = append(key, ':')
	key = strconv.AppendInt(key, end, 10)
	return key
}

func (m *Manager) putMetaLocked(entry *Entry) error {
	var old Entry
	err := m.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		if previous := b.Get([]byte(entry.Key)); previous != nil {
			_ = json.Unmarshal(previous, &old)
		}
		data, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		return b.Put([]byte(entry.Key), data)
	})
	if err == nil {
		if old.Digest != entry.Digest {
			m.removeDigestKeyLocked(old.Digest, old.Key)
		}
		m.addDigestKeyLocked(entry.Digest, entry.Key)
	}
	return err
}

func (m *Manager) deleteLocked(key string) error {
	var entry Entry
	_ = m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		v := b.Get([]byte(key))
		if v != nil {
			_ = json.Unmarshal(v, &entry)
		}
		return nil
	})
	if entry.FilePath != "" {
		_ = os.Remove(entry.FilePath)
	}
	err := m.db.Update(func(tx *bbolt.Tx) error {
		return tx.Bucket(bucketMeta).Delete([]byte(key))
	})
	if err == nil {
		m.removeDigestKeyLocked(entry.Digest, key)
		m.invalidateStatsLocked()
	}
	return err
}

// ReapExpired 删除「TTL 过期且超过宽限窗口」的条目，返回删除条数与释放字节数。
// 只处理有 TTL 的条目；在飞写入（activeGuards）和刚被替换的条目会跳过。
func (m *Manager) ReapExpired(grace time.Duration) (int, int64) {
	if grace < 0 {
		grace = 0
	}
	now := time.Now()
	type victim struct {
		key       string
		size      int64
		createdAt time.Time
	}
	var victims []victim
	_ = m.db.View(func(tx *bbolt.Tx) error {
		return tx.Bucket(bucketMeta).ForEach(func(k, v []byte) error {
			var e Entry
			if json.Unmarshal(v, &e) != nil {
				return nil
			}
			ttl := effectiveEntryTTL(e)
			if ttl <= 0 {
				return nil // 没有 TTL 的条目靠容量淘汰，不在这里动
			}
			if e.CreatedAt.IsZero() {
				return nil // 元数据异常：宁可留着等校验，不按零值时间误删
			}
			deadline := e.CreatedAt.Add(time.Duration(ttl) * time.Second).Add(grace)
			if now.Before(deadline) {
				return nil
			}
			victims = append(victims, victim{key: string(k), size: e.Size, createdAt: e.CreatedAt})
			return nil
		})
	})
	if len(victims) == 0 {
		return 0, 0
	}

	var n int
	var freed int64
	for _, v := range victims {
		m.mu.Lock()
		if m.clearing || m.activeGuards[v.key] > 0 {
			m.mu.Unlock()
			continue // 清空缓存中/正在下载，别拔
		}
		// 扫描到此条之间可能已被回源替换成新条目，按 CreatedAt 确认再删
		var cur Entry
		_ = m.db.View(func(tx *bbolt.Tx) error {
			if raw := tx.Bucket(bucketMeta).Get([]byte(v.key)); raw != nil {
				_ = json.Unmarshal(raw, &cur)
			}
			return nil
		})
		if cur.Key == "" || !cur.CreatedAt.Equal(v.createdAt) {
			m.mu.Unlock()
			continue
		}
		err := m.deleteLocked(v.key)
		m.mu.Unlock()
		if err == nil {
			n++
			freed += v.size
		}
	}
	return n, freed
}

func (m *Manager) evictLocked(protectKeys ...string) error {
	protect := map[string]struct{}{}
	for _, k := range protectKeys {
		if k = strings.TrimSpace(k); k != "" {
			protect[k] = struct{}{}
		}
	}
	type item struct {
		key string
		e   Entry
	}
	var items []item
	var total int64
	_ = m.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketMeta)
		return b.ForEach(func(k, v []byte) error {
			var e Entry
			if json.Unmarshal(v, &e) == nil {
				items = append(items, item{key: string(k), e: e})
				total += e.Size
			}
			return nil
		})
	})
	if total <= m.maxSize {
		return nil
	}
	target := m.maxSize
	// 超过 80% 时多腾出一些空间
	if float64(total) >= float64(m.maxSize)*0.80 {
		target = int64(float64(m.maxSize) * 0.75)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].e.LastAccess.Before(items[j].e.LastAccess)
	})
	var victims []string
	for _, it := range items {
		if total <= target {
			break
		}
		if _, skip := protect[it.key]; skip {
			continue
		}
		victims = append(victims, it.key)
		total -= it.e.Size
	}
	if len(victims) == 0 {
		return nil
	}
	// 一次淘汰可能有几千条，而每条 deleteLocked 都带一次 bbolt fsync：
	// 全程持锁会把整个缓存读写路径卡住数秒（调小配额时尤其明显）。
	// 这里放开锁逐条删除，让等待中的请求能插进来；返回前恢复调用方的持锁约定。
	m.mu.Unlock()
	defer m.mu.Lock()
	for _, key := range victims {
		m.mu.Lock()
		_ = m.deleteLocked(key)
		m.mu.Unlock()
	}
	return nil
}

// trustedDigestHex 仅接受已是裸 sha256 hex 的可信摘要；SRI 等仍走整文件校验。
// storedUpstreamDigest 保留上游声明的可用摘要：sha256 hex，或 HF 非 LFS 文件的
// git blob 对象 ID（git-sha1:<40 hex>）。后者只有带上 blob 头才能校验，
// 用前缀区分于普通 sha1(内容)。
func storedUpstreamDigest(v string) string {
	if h := trustedDigestHex(v); h != "" {
		return h
	}
	low := strings.ToLower(strings.TrimSpace(v))
	if strings.HasPrefix(low, "git-sha1:") && gitsha1.Valid(strings.TrimPrefix(low, "git-sha1:")) {
		return low
	}
	return ""
}

func trustedDigestHex(digest string) string {
	d := strings.ToLower(strings.TrimSpace(digest))
	if len(d) != 64 {
		return ""
	}
	for i := 0; i < len(d); i++ {
		c := d[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return d
}

func fileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileSHA1Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fileBlake2bHex 计算 blake2b-256（PyPI 内容寻址路径使用的算法）。
func fileBlake2bHex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h, err := blake2b.New256(nil)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileDigestBase64(path string, h hash.Hash) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}

// verifyAndNormalizeDigest 校验期望摘要（裸 sha256 hex / SRI），成功后返回用于入库的小写 sha256 hex。
func verifyAndNormalizeDigest(path, expected string) (string, error) {
	exp := strings.TrimSpace(expected)
	if exp == "" {
		return "", nil
	}
	sumHex, err := fileSHA256Hex(path)
	if err != nil {
		return "", err
	}
	switch {
	case strings.HasPrefix(exp, "sha512-"):
		sum, err := fileDigestBase64(path, sha512.New())
		if err != nil {
			return "", err
		}
		want := strings.TrimPrefix(exp, "sha512-")
		if sum != want {
			return "", fmt.Errorf("sha512 mismatch: want %s got %s", want, sum)
		}
		return sumHex, nil
	case strings.HasPrefix(exp, "sha256-"):
		sum, err := fileDigestBase64(path, sha256.New())
		if err != nil {
			return "", err
		}
		want := strings.TrimPrefix(exp, "sha256-")
		if sum != want {
			return "", fmt.Errorf("sha256 mismatch: want %s got %s", want, sum)
		}
		return sumHex, nil
	case strings.HasPrefix(exp, "sha1:"):
		// Maven 仓库常只发布 .sha1；仍按它校验，入库摘要统一换算成 sha256。
		want := strings.ToLower(strings.TrimPrefix(exp, "sha1:"))
		sum, err := fileSHA1Hex(path)
		if err != nil {
			return "", err
		}
		if sum != want {
			return "", fmt.Errorf("sha1 mismatch: want %s got %s", want, sum)
		}
		return sumHex, nil
	case strings.HasPrefix(exp, "blake2b:"):
		// PyPI 内容寻址路径 /packages/ab/cd/<60 hex>/ 上的 blake2b-256；入库同样换算成 sha256。
		want := strings.ToLower(strings.TrimPrefix(exp, "blake2b:"))
		sum, err := fileBlake2bHex(path)
		if err != nil {
			return "", err
		}
		if sum != want {
			return "", fmt.Errorf("blake2b mismatch: want %s got %s", want, sum)
		}
		return sumHex, nil
	case strings.HasPrefix(exp, "git-sha1:"):
		// Hugging Face 非 LFS 文件：上游 ETag 是 git blob 对象 ID，带 blob 头才是它。
		want := strings.ToLower(strings.TrimPrefix(exp, "git-sha1:"))
		sum, err := gitsha1.File(path)
		if err != nil {
			return "", err
		}
		if sum != want {
			return "", fmt.Errorf("git-sha1 mismatch: want %s got %s", want, sum)
		}
		return sumHex, nil
	default:
		if !strings.EqualFold(sumHex, exp) {
			return "", fmt.Errorf("sha256 mismatch: want %s got %s", exp, sumHex)
		}
		return strings.ToLower(sumHex), nil
	}
}
