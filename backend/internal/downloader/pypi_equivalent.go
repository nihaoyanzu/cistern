package downloader

import (
	"os"
	"strings"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

// OpenEquivalentPyPI reuses bytes cached under another mirror URL only when
// both entries have the same trusted index SHA-256 and the file still hashes to it.
func (e *Engine) OpenEquivalentPyPI(expected string) (*cache.Entry, *os.File, bool) {
	expected = strings.ToLower(strings.TrimSpace(expected))
	if len(expected) != 64 || !isHex64(expected) {
		return nil, nil, false
	}
	for _, candidate := range e.cache.FindByDigest(expected) {
		if candidate.Kind != "package" || cache.ClassifyPlatform(candidate) != "pypi" || !strings.EqualFold(candidate.Digest, expected) {
			continue
		}
		entry, file, ok := e.cache.Open(candidate.Key, "pypi")
		if !ok {
			continue
		}
		if CachedMatchesDigest(entry, expected) {
			return entry, file, true
		}
		file.Close()
		_ = e.cache.Delete(candidate.Key)
	}
	return nil, nil, false
}
