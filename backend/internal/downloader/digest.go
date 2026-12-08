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
)

// digests 记录完整 URL（及去 query）-> 摘要；值为 sha256 hex 或 SRI。
var digests sync.Map
var digestSeen sync.Map
var digestCount atomic.Int64

const maxRememberedDigests = 100000

// digestSaveDebounce 落盘节流：整份 digests.json 有 20MB+，频繁重写会持续占用磁盘带宽
const digestSaveDebounce = 30 * time.Second

var (
	digestPersistPath string
	digestPersistMu   sync.Mutex
	digestDirty       bool
	digestSaveSched   bool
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
	return strings.HasPrefix(v, "sha256-") || strings.HasPrefix(v, "sha512-") || strings.HasPrefix(v, "sha1:")
}

func normalizeStoredDigest(v string) string {
	v = strings.TrimSpace(v)
	if len(v) == 64 && isHex64(v) {
		return strings.ToLower(v)
	}
	if strings.HasPrefix(strings.ToLower(v), "sha1:") {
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
	if digestSaveSched || digestPersistPath == "" {
		digestPersistMu.Unlock()
		return
	}
	digestSaveSched = true
	digestPersistMu.Unlock()
	go func() {
		// 摘要只是个加速器（丢了就重新校验），不值得每 2 秒重写整份 20MB+ 文件；
		// 大批量下载时这里会持续 dirty，写成 30 秒节流 + 退出时 FlushDigests 兜底。
		time.Sleep(digestSaveDebounce)
		flushDigests()
	}()
}

func flushDigests() {
	digestPersistMu.Lock()
	defer digestPersistMu.Unlock()
	digestSaveSched = false
	if !digestDirty || digestPersistPath == "" {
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
		return
	}
	tmp := digestPersistPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, digestPersistPath); err != nil {
		return
	}
	digestDirty = false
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
	sort.Slice(items, func(i, j int) bool { return items[i].seen < items[j].seen })
	for i := 0; i < len(items)-maxRememberedDigests; i++ {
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
func RememberDigestValue(rawURL, value string) {
	v := strings.ToLower(strings.TrimSpace(value))
	switch {
	case len(v) == 64 && isHex64(v):
		RememberDigest(rawURL, v)
	case strings.HasPrefix(v, "sha1:") && len(v) == 45 && isLowerHex(v[5:]):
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

func (opt *Options) resolveExpectedDigest() {
	if opt.ExpectedSHA256 != "" {
		return
	}
	if d := LookupDigest(opt.metaSource()); d != "" {
		opt.ExpectedSHA256 = d
		return
	}
	if d := LookupDigest(opt.URL); d != "" {
		opt.ExpectedSHA256 = d
		return
	}
	// Hugging Face 的 X-Linked-Etag 就是 git LFS oid（文件 sha256），
	// 之前只记进 UpstreamDigest 当强 ETag 用；这里直接当期望摘要参与校验。
	if d := trustedSHA256Hex(opt.LinkedDigest); d != "" {
		opt.ExpectedSHA256 = d
	}
}

func verifyAndRemember(path string, opt Options) error {
	exp := strings.TrimSpace(opt.ExpectedSHA256)
	if exp == "" {
		return nil
	}
	switch {
	case strings.HasPrefix(exp, "sha512-"):
		sum, err := fileDigestBase64(path, sha512.New())
		if err != nil {
			return err
		}
		want := strings.TrimPrefix(exp, "sha512-")
		if sum != want {
			_ = os.Remove(path)
			return fmt.Errorf("sha512 mismatch: want %s got %s", want, sum)
		}
		RememberIntegrity(opt.metaSource(), exp)
		RememberIntegrity(opt.URL, exp)
		return nil
	case strings.HasPrefix(exp, "sha1:"):
		sum, err := fileSHA1(path)
		if err != nil {
			return err
		}
		want := strings.ToLower(strings.TrimPrefix(exp, "sha1:"))
		if sum != want {
			_ = os.Remove(path)
			return fmt.Errorf("sha1 mismatch: want %s got %s", want, sum)
		}
		RememberDigestValue(opt.metaSource(), exp)
		RememberDigestValue(opt.URL, exp)
		return nil
	case strings.HasPrefix(exp, "sha256-"):
		sum, err := fileDigestBase64(path, sha256.New())
		if err != nil {
			return err
		}
		want := strings.TrimPrefix(exp, "sha256-")
		if sum != want {
			_ = os.Remove(path)
			return fmt.Errorf("sha256 mismatch: want %s got %s", want, sum)
		}
		RememberIntegrity(opt.metaSource(), exp)
		RememberIntegrity(opt.URL, exp)
		return nil
	default:
		sum, err := fileSHA256(path)
		if err != nil {
			return err
		}
		if !strings.EqualFold(sum, exp) {
			_ = os.Remove(path)
			return fmt.Errorf("sha256 mismatch: want %s got %s", exp, sum)
		}
		RememberDigest(opt.metaSource(), sum)
		RememberDigest(opt.URL, sum)
		return nil
	}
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
