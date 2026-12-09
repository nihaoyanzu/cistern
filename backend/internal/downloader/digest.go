package downloader

import (
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/blake2b"

	"github.com/nihaoyanzu/cistern/internal/gitsha1"
)

// digests 记录完整 URL（及去 query）-> 摘要；值为 sha256 hex 或 SRI。
var digests sync.Map
var digestSeen sync.Map
var digestCount atomic.Int64

const maxRememberedDigests = 300000

// digestSaveDebounce 落盘节流：整份 digests.json 可达数十 MB，频繁重写会持续占用磁盘带宽。
// 只在新攒够 digestFlushMinNew 条或距上次落盘超过 digestFlushMaxDelay 时真正重写，
// 正常小幅下载走后者（最多延迟 2 分钟），大批量预取走前者。
const (
	digestSaveDebounce = 30 * time.Second
	digestFlushMinNew  = 2000
	digestFlushMaxWait = 2 * time.Minute
)

var (
	digestPersistPath string
	digestPersistMu   sync.Mutex
	digestDirty       bool
	digestSaveSched   bool
	digestPending     int
	digestLastFlush   time.Time
)

// InitDigestPersist 从 cache 目录加载并定期落盘 digests。
func InitDigestPersist(cacheDir string) {
	digestPersistPath = filepath.Join(cacheDir, "digests.json")
	loadDigestsFile()
}

func loadDigestsFile() {
	if digestPersistPath == "" {
		return
	}
	b, err := os.ReadFile(digestPersistPath)
	if err != nil {
		return
	}
	var m map[string]string
	if json.Unmarshal(b, &m) != nil {
		return
	}
	for k, v := range m {
		if k == "" || !validStoredDigest(v) {
			continue
		}
		rememberDigestValue(k, normalizeStoredDigest(v))
	}
	pruneRememberedDigests()
}

func validStoredDigest(v string) bool {
	v = strings.TrimSpace(v)
	if len(v) == 64 && isHex64(v) {
		return true
	}
	return strings.HasPrefix(v, "sha256-") || strings.HasPrefix(v, "sha512-") ||
		strings.HasPrefix(v, "sha1:") || strings.HasPrefix(v, "git-sha1:")
}

func normalizeStoredDigest(v string) string {
	v = strings.TrimSpace(v)
	if len(v) == 64 && isHex64(v) {
		return strings.ToLower(v)
	}
	if strings.HasPrefix(strings.ToLower(v), "sha1:") || strings.HasPrefix(strings.ToLower(v), "git-sha1:") {
		return strings.ToLower(v)
	}
	return v
}

// isLowerHex 小写十六进制串（长度不限）。
func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func scheduleDigestSave() {
	digestPersistMu.Lock()
	digestDirty = true
	digestPending++
	if digestSaveSched || digestPersistPath == "" {
		digestPersistMu.Unlock()
		return
	}
	digestSaveSched = true
	digestPersistMu.Unlock()
	go digestSaveLoop()
}

// digestSaveLoop 周期性检查是否值得整份重写 digests.json；
// 攒够 digestFlushMinNew 条或达到 digestFlushMaxWait 才落盘，避免大批量下载时反复写几十 MB。
func digestSaveLoop() {
	ticker := time.NewTicker(digestSaveDebounce)
	defer ticker.Stop()
	for range ticker.C {
		digestPersistMu.Lock()
		dirty := digestDirty
		pending := digestPending
		lastFlush := digestLastFlush
		digestPersistMu.Unlock()
		if !dirty {
			digestPersistMu.Lock()
			digestSaveSched = false
			digestPersistMu.Unlock()
			return
		}
		if pending < digestFlushMinNew && time.Since(lastFlush) < digestFlushMaxWait {
			continue
		}
		flushDigests()
		digestPersistMu.Lock()
		if !digestDirty {
			digestSaveSched = false
			digestPersistMu.Unlock()
			return
		}
		// 仍有新摘要未写入（或落盘失败）：保持调度标记，下一轮继续
		digestSaveSched = true
		digestPersistMu.Unlock()
	}
}

func flushDigests() {
	digestPersistMu.Lock()
	defer digestPersistMu.Unlock()
	if !digestDirty || digestPersistPath == "" {
		digestSaveSched = false
		digestPending = 0
		return
	}
	pruneRememberedDigests()
	out := map[string]string{}
	digests.Range(func(k, v any) bool {
		ks, _ := k.(string)
		vs, _ := v.(string)
		if ks != "" && vs != "" {
			out[ks] = vs
		}
		return true
	})
	b, err := json.Marshal(out)
	if err != nil {
		digestSaveSched = false
		return
	}
	tmp := digestPersistPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		digestSaveSched = false
		return
	}
	if err := os.Rename(tmp, digestPersistPath); err != nil {
		digestSaveSched = false
		return
	}
	digestDirty = false
	digestPending = 0
	digestLastFlush = time.Now()
	digestSaveSched = false
}

func FlushDigests() { flushDigests() }

func rememberDigestValue(key, value string) {
	if _, loaded := digests.LoadOrStore(key, value); !loaded {
		digestCount.Add(1)
	} else {
		digests.Store(key, value)
	}
	digestSeen.Store(key, time.Now().UnixNano())
}

func pruneRememberedDigests() {
	if digestCount.Load() <= maxRememberedDigests {
		return
	}
	type item struct {
		key  string
		seen int64
	}
	items := make([]item, 0, digestCount.Load())
	digests.Range(func(k, _ any) bool {
		key := k.(string)
		seen, _ := digestSeen.Load(key)
		at, _ := seen.(int64)
		items = append(items, item{key, at})
		return true
	})
	if len(items) <= maxRememberedDigests {
		return
	}
	// 一次削到 80%：避免每批新摘要都触发整表排序（历史上逐条 trim 到上限的写法在大批量预取时很吃 CPU）
	target := maxRememberedDigests * 4 / 5
	sort.Slice(items, func(i, j int) bool { return items[i].seen < items[j].seen })
	for i := 0; i < len(items)-target; i++ {
		if current, ok := digestSeen.Load(items[i].key); !ok || current.(int64) != items[i].seen {
			continue
		}
		if _, loaded := digests.LoadAndDelete(items[i].key); loaded {
			digestCount.Add(-1)
		}
		digestSeen.Delete(items[i].key)
	}
}

func RememberDigest(rawURL, sha256hex string) {
	sha256hex = strings.ToLower(strings.TrimSpace(sha256hex))
	if sha256hex == "" || len(sha256hex) != 64 || !isHex64(sha256hex) {
		return
	}
	storeDigest(rawURL, sha256hex)
}

// RememberDigestValue 记录裸 sha256 hex、sha1:<hex> 或 SRI 形式的期望摘要。
// blake2b: 来自内容寻址路径、随时可重算，故不进摘要表（见 storeDigest）。
func RememberDigestValue(rawURL, value string) {
	v := strings.ToLower(strings.TrimSpace(value))
	switch {
	case len(v) == 64 && isHex64(v):
		RememberDigest(rawURL, v)
	case strings.HasPrefix(v, "sha1:") && len(v) == 45 && isLowerHex(v[5:]):
		storeDigest(rawURL, v)
	case strings.HasPrefix(v, "git-sha1:") && len(v) == 49 && isLowerHex(v[9:]):
		storeDigest(rawURL, v)
	case strings.HasPrefix(v, "sha256-"), strings.HasPrefix(v, "sha512-"):
		storeDigest(rawURL, v)
	}
}

// RememberIntegrity 记录 npm SRI（sha512-… / sha256-…）或裸 sha256 hex。
func RememberIntegrity(rawURL, integrity string) {
	integrity = strings.TrimSpace(integrity)
	if integrity == "" {
		return
	}
	if len(integrity) == 64 && isHex64(integrity) {
		RememberDigest(rawURL, integrity)
		return
	}
	if strings.HasPrefix(integrity, "sha256-") || strings.HasPrefix(integrity, "sha512-") {
		storeDigest(rawURL, integrity)
	}
}

func storeDigest(rawURL, value string) {
	clean := stripFragment(rawURL)
	if clean == "" || value == "" {
		return
	}
	// blake2b 摘要来自内容寻址路径本身（/packages/ab/cd/<60 hex>/），随时可重算，
	// 不必占用摘要表；否则十几万个 PyPI 文件会把真正需要记住的 sha256 挤出去。
	if strings.HasPrefix(value, "blake2b:") {
		return
	}
	rememberDigestValue(clean, value)
	// 仅完整 URL（及去 query）建索引，避免 path.Base 跨包碰撞
	if u, err := url.Parse(clean); err == nil {
		u.RawQuery = ""
		u.Fragment = ""
		if s := u.String(); s != "" && s != clean {
			rememberDigestValue(s, value)
		}
	}
	scheduleDigestSave()
}

func LookupDigest(rawURL string) string {
	clean := stripFragment(rawURL)
	if v, ok := digests.Load(clean); ok {
		digestSeen.Store(clean, time.Now().UnixNano())
		return v.(string)
	}
	if u, err := url.Parse(clean); err == nil {
		u.RawQuery = ""
		u.Fragment = ""
		if v, ok := digests.Load(u.String()); ok {
			digestSeen.Store(u.String(), time.Now().UnixNano())
			return v.(string)
		}
	}
	return ""
}

func stripFragment(raw string) string {
	if i := strings.IndexByte(raw, '#'); i >= 0 {
		return raw[:i]
	}
	return raw
}

// upstreamDigestForMeta 返回入库时要记录的上游声明摘要：
// HF LFS 是 sha256（X-Linked-Etag），非 LFS 文件则是 git blob 对象 ID。
// 两者都要落进条目，命中时才能给客户端返回正确的强校验器 ETag。
func (opt Options) upstreamDigestForMeta() string {
	if opt.LinkedDigest != "" {
		return opt.LinkedDigest
	}
	if strings.HasPrefix(opt.ExpectedSHA256, "git-sha1:") {
		return opt.ExpectedSHA256
	}
	return ""
}

func (opt *Options) resolveExpectedDigest() {
	if opt.ExpectedSHA256 != "" {
		return
	}
	// 可变来源（HF 分支等）：摘要表里按 URL 记住的历史值已经过期，不能再用。
	if !opt.MutableSource {
		if d := LookupDigest(opt.metaSource()); d != "" {
			opt.ExpectedSHA256 = d
			return
		}
		if d := LookupDigest(opt.URL); d != "" {
			opt.ExpectedSHA256 = d
			return
		}
	}
	// Hugging Face 的 X-Linked-Etag 就是 git LFS oid（文件 sha256），
	// 之前只记进 UpstreamDigest 当强 ETag 用；这里直接当期望摘要参与校验。
	if d := trustedSHA256Hex(opt.LinkedDigest); d != "" {
		opt.ExpectedSHA256 = d
	}
}

// verifyAndRemember 按 opt.ExpectedSHA256 校验整文件，返回入库用的 sha256 hex。
// 一次读取同时算 sha256 与期望算法（sha512/sha1/blake2b），
// 调用方用返回的 sha256 入库即可，避免 cache.Put 再整文件重算一次。
func verifyAndRemember(path string, opt Options) (string, error) {
	exp := strings.TrimSpace(opt.ExpectedSHA256)
	if exp == "" {
		return "", nil
	}
	// git blob 对象 ID 需要带 "blob <size>\0" 头，与其它算法不同，单独处理。
	if strings.HasPrefix(exp, "git-sha1:") {
		want := strings.ToLower(strings.TrimPrefix(exp, "git-sha1:"))
		sum, err := fileSHA256(path)
		if err != nil {
			return "", err
		}
		got, err := gitsha1.File(path)
		if err != nil {
			return "", err
		}
		if got != want {
			_ = os.Remove(path)
			return "", fmt.Errorf("git-sha1 mismatch: want %s got %s", want, got)
		}
		if !opt.MutableSource {
			RememberDigestValue(opt.metaSource(), exp)
			RememberDigestValue(opt.URL, exp)
		}
		return sum, nil
	}
	var (
		extra hash.Hash // 除 sha256 外的期望算法
		want  string
		kind  string
	)
	switch {
	case strings.HasPrefix(exp, "sha512-"):
		extra, want, kind = sha512.New(), strings.TrimPrefix(exp, "sha512-"), "sha512"
	case strings.HasPrefix(exp, "sha1:"):
		extra, want, kind = sha1.New(), strings.ToLower(strings.TrimPrefix(exp, "sha1:")), "sha1"
	case strings.HasPrefix(exp, "sha256-"):
		kind, want = "sha256-sri", strings.TrimPrefix(exp, "sha256-")
	case strings.HasPrefix(exp, "blake2b:"):
		h, err := blake2b.New256(nil)
		if err != nil {
			return "", err
		}
		extra, want, kind = h, strings.ToLower(strings.TrimPrefix(exp, "blake2b:")), "blake2b"
	case len(exp) == 64:
		kind, want = "sha256", strings.ToLower(exp)
	default:
		return "", nil
	}

	sum256 := sha256.New()
	writers := []io.Writer{sum256}
	if extra != nil {
		writers = append(writers, extra)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(io.MultiWriter(writers...), f)
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	sha256Hex := hex.EncodeToString(sum256.Sum(nil))

	var got string
	switch kind {
	case "sha512":
		got = base64.StdEncoding.EncodeToString(extra.Sum(nil))
	case "sha1", "blake2b":
		got = hex.EncodeToString(extra.Sum(nil))
	case "sha256-sri":
		got = base64.StdEncoding.EncodeToString(sum256.Sum(nil))
	default:
		got = sha256Hex
	}
	if got != want {
		_ = os.Remove(path)
		return "", fmt.Errorf("%s mismatch: want %s got %s", kind, want, got)
	}
	// 可变来源只校验、不按 URL 记忆：下次上游更新时旧摘要会把新内容判成错误。
	if !opt.MutableSource {
		switch kind {
		case "sha512", "sha256-sri":
			RememberIntegrity(opt.metaSource(), exp)
			RememberIntegrity(opt.URL, exp)
		case "sha1":
			RememberDigestValue(opt.metaSource(), exp)
			RememberDigestValue(opt.URL, exp)
		case "blake2b":
			RememberDigestValue(opt.metaSource(), exp)
			RememberDigestValue(opt.URL, exp)
		default:
			RememberDigest(opt.metaSource(), sha256Hex)
			RememberDigest(opt.URL, sha256Hex)
		}
	}
	return sha256Hex, nil
}

func fileSHA256(path string) (string, error) {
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

func fileSHA1(path string) (string, error) {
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
