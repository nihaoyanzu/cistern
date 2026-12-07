package downloader

import "strings"

// PackageTTL keeps mutable Maven snapshot paths from living forever in the cache.
func PackageTTL(platform, sourceURL string, configured int) int {
	if platform == "maven" && strings.Contains(strings.ToUpper(sourceURL), "-SNAPSHOT/") {
		if configured <= 0 || configured > 300 {
			return 300
		}
	}
	return configured
}
