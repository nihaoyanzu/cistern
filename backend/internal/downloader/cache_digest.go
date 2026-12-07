package downloader

import (
	"crypto/sha256"
	"crypto/sha512"
	"strings"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

// CachedMatchesDigest validates a cached artifact against a digest from its index.
// Older entries may have no recorded digest, so hash their file before serving.
func CachedMatchesDigest(entry *cache.Entry, expected string) bool {
	if entry == nil || expected == "" {
		return entry != nil
	}
	expected = strings.TrimSpace(expected)
	switch {
	case strings.HasPrefix(expected, "sha512-"):
		actual, err := fileDigestBase64(entry.FilePath, sha512.New())
		return err == nil && actual == strings.TrimPrefix(expected, "sha512-")
	case strings.HasPrefix(expected, "sha256-"):
		actual, err := fileDigestBase64(entry.FilePath, sha256.New())
		return err == nil && actual == strings.TrimPrefix(expected, "sha256-")
	case len(expected) == 64 && isHex64(expected):
		if entry.Digest != "" && !strings.EqualFold(entry.Digest, expected) {
			return false
		}
		actual, err := fileSHA256(entry.FilePath)
		return err == nil && strings.EqualFold(actual, expected)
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
