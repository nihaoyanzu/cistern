package downloader

import (
	"crypto/sha256"
	"crypto/sha512"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/gitsha1"
)

// 命中校验记忆：缓存条目的 filePath -> 已算过的摘要 + (size, mtime) 指纹。
// 没有这层记忆时，每个带 Digest 的条目每次 HIT 都要整文件重算 sha256，
// 大 wheel / Docker 大层每次命中都要把整个文件读一遍（实测 300MB ≈ 150ms）。
var verifiedFiles sync.Map // path -> verifiedFile
var verifiedCount atomic.Int64

// digestComputeCount 统计真正落到磁盘的重算次数（测试用）。
var digestComputeCount atomic.Int64

const maxVerifiedFiles = 20000

type verifiedFile struct {
	size      int64
	modNS     int64
	sha256Hex string // 小写 hex
	sha256B64 string // SRI sha256-… 的 base64
	sha512B64 string // SRI sha512-… 的 base64
	sha1Hex   string // Maven .sha1 副文件
	blake2Hex string // PyPI 内容寻址路径的 blake2b-256
	gitSha1   string // HF 非 LFS 文件的 git blob 对象 ID
	at        time.Time
}

func fileFingerprint(info os.FileInfo) (int64, int64) {
	return info.Size(), info.ModTime().UnixNano()
}

func loadVerified(path string, size, modNS int64) (verifiedFile, bool) {
	v, ok := verifiedFiles.Load(path)
	if !ok {
		return verifiedFile{}, false
	}
	vf := v.(verifiedFile)
	if vf.size != size || vf.modNS != modNS {
		return verifiedFile{}, false
	}
	return vf, true
}

func storeVerified(path string, vf verifiedFile) {
	vf.at = time.Now()
	if _, loaded := verifiedFiles.LoadOrStore(path, vf); loaded {
		verifiedFiles.Store(path, vf)
	} else if verifiedCount.Add(1) > maxVerifiedFiles {
		pruneVerifiedFiles()
	}
}

// pruneVerifiedFiles 淘汰最旧的一半记录；只是加速器，清空也不影响正确性。
func pruneVerifiedFiles() {
	type item struct {
		path string
		at   time.Time
	}
	items := make([]item, 0, maxVerifiedFiles+1)
	verifiedFiles.Range(func(k, v any) bool {
		items = append(items, item{k.(string), v.(verifiedFile).at})
		return true
	})
	if len(items) <= maxVerifiedFiles {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	for i := 0; i < len(items)/2; i++ {
		if _, loaded := verifiedFiles.LoadAndDelete(items[i].path); loaded {
			verifiedCount.Add(-1)
		}
	}
}

// RememberVerifiedFile 在写入缓存后种下记忆，避免第一次 HIT 又重算整个文件。
func RememberVerifiedFile(path, sha256hex string) {
	sha256hex = strings.ToLower(strings.TrimSpace(sha256hex))
	if path == "" || len(sha256hex) != 64 || !isHex64(sha256hex) {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		return
	}
	size, modNS := fileFingerprint(info)
	storeVerified(path, verifiedFile{size: size, modNS: modNS, sha256Hex: sha256hex})
}

// CachedMatchesDigest validates a cached artifact against a digest from its index.
// 校验结果按 (size, mtime) 记忆；文件被改动过才会重新整文件计算。
func CachedMatchesDigest(entry *cache.Entry, expected string) bool {
	if entry == nil {
		return false
	}
	expected = strings.TrimSpace(expected)
	if expected == "" {
		return true
	}
	info, err := os.Stat(entry.FilePath)
	if err != nil {
		return false
	}
	size, modNS := fileFingerprint(info)
	memo, memoOK := loadVerified(entry.FilePath, size, modNS)

	switch {
	case strings.HasPrefix(expected, "sha512-"):
		if !memoOK || memo.sha512B64 == "" {
			digestComputeCount.Add(1)
			sum, err := fileDigestBase64(entry.FilePath, sha512.New())
			if err != nil {
				return false
			}
			memo.sha512B64 = sum
			memo.size, memo.modNS = size, modNS
			storeVerified(entry.FilePath, memo)
		}
		return memo.sha512B64 == strings.TrimPrefix(expected, "sha512-")
	case strings.HasPrefix(expected, "sha256-"):
		if !memoOK || memo.sha256B64 == "" {
			digestComputeCount.Add(1)
			sum, err := fileDigestBase64(entry.FilePath, sha256.New())
			if err != nil {
				return false
			}
			memo.sha256B64 = sum
			memo.size, memo.modNS = size, modNS
			storeVerified(entry.FilePath, memo)
		}
		return memo.sha256B64 == strings.TrimPrefix(expected, "sha256-")
	case strings.HasPrefix(expected, "sha1:"):
		if !memoOK || memo.sha1Hex == "" {
			digestComputeCount.Add(1)
			sum, err := fileSHA1(entry.FilePath)
			if err != nil {
				return false
			}
			memo.sha1Hex = sum
			memo.size, memo.modNS = size, modNS
			storeVerified(entry.FilePath, memo)
		}
		want := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(expected, "sha1:")))
		if want == "" {
			return false
		}
		return memo.sha1Hex == want
	case strings.HasPrefix(expected, "blake2b:"):
		want := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(expected, "blake2b:")))
		if want == "" {
			return false
		}
		if !memoOK || memo.blake2Hex == "" {
			digestComputeCount.Add(1)
			sum, err := fileBlake2bHex(entry.FilePath)
			if err != nil {
				return false
			}
			memo.blake2Hex = sum
			memo.size, memo.modNS = size, modNS
			storeVerified(entry.FilePath, memo)
		}
		return memo.blake2Hex == want
	case strings.HasPrefix(expected, "git-sha1:"):
		want := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(expected, "git-sha1:")))
		if want == "" {
			return false
		}
		if !memoOK || memo.gitSha1 == "" {
			digestComputeCount.Add(1)
			sum, err := gitsha1.File(entry.FilePath)
			if err != nil {
				return false
			}
			memo.gitSha1 = sum
			memo.size, memo.modNS = size, modNS
			storeVerified(entry.FilePath, memo)
		}
		return memo.gitSha1 == want
	case len(expected) == 64 && isHex64(expected):
		expected = strings.ToLower(expected)
		if entry.Digest != "" && !strings.EqualFold(entry.Digest, expected) {
			return false
		}
		if !memoOK || memo.sha256Hex == "" {
			digestComputeCount.Add(1)
			sum, err := fileSHA256(entry.FilePath)
			if err != nil {
				return false
			}
			memo.sha256Hex = sum
			memo.size, memo.modNS = size, modNS
			storeVerified(entry.FilePath, memo)
		}
		return strings.EqualFold(memo.sha256Hex, expected)
	default:
		return false
	}
}

// CachedMatchesKnownDigest keeps verifying a cached file after a URL digest hint expires.
func CachedMatchesKnownDigest(entry *cache.Entry, expected string) bool {
	if expected == "" && entry != nil {
		expected = entry.Digest
	}
	return CachedMatchesDigest(entry, expected)
}
