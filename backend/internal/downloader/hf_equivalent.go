package downloader

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

// OpenEquivalentHF reuses a cached file addressed through another revision URL
// only after the requested revision resolves to the same immutable commit.
func (e *Engine) OpenEquivalentHF(ctx context.Context, sourceURL string, headers http.Header) (*cache.Entry, *os.File, bool) {
	repo, revision, filePath, ok := hfFileIdentity(sourceURL)
	if !ok {
		return nil, nil, false
	}
	candidates := make([]cache.Entry, 0)
	for _, entry := range e.cache.List() {
		if entry.Kind != "package" || entry.RepoCommit == "" && entry.UpstreamETag == "" {
			continue
		}
		candidateRepo, _, candidateFile, valid := hfFileIdentity(entry.SourceURL)
		if valid && candidateRepo == repo && candidateFile == filePath {
			candidates = append(candidates, entry)
		}
	}
	if len(candidates) == 0 {
		return nil, nil, false
	}
	commit := revision
	var size int64
	var etag string
	needsProbe := !isCommitRevision(revision)
	for _, candidate := range candidates {
		if candidate.RepoCommit == "" {
			needsProbe = true
			break
		}
	}
	if needsProbe {
		probeCtx, meta := WithHubFileMeta(ctx)
		var err error
		size, _, _, etag, err = e.headWithETag(probeCtx, Options{URL: sourceURL, Headers: headers})
		if err != nil {
			return nil, nil, false
		}
		if captured := meta.GetRepoCommit(); captured != "" {
			commit = captured
		}
	}
	if !isCommitRevision(commit) {
		return nil, nil, false
	}
	for _, candidate := range candidates {
		if size > 0 && candidate.Size != size {
			continue
		}
		matchCommit := strings.EqualFold(candidate.RepoCommit, commit)
		matchETag := candidate.RepoCommit == "" && etag != "" && !strings.HasPrefix(etag, "W/") && candidate.UpstreamETag == etag
		if !matchCommit && !matchETag {
			continue
		}
		if matchCommit && etag != "" && candidate.UpstreamETag != "" && candidate.UpstreamETag != etag {
			continue
		}
		if entry, file, ok := e.cache.Open(candidate.Key, "huggingface"); ok {
			if entry.RepoCommit == "" && e.cache.SetRepoCommit(entry.Key, commit) == nil {
				entry.RepoCommit = commit
			}
			return entry, file, true
		}
	}
	return nil, nil, false
}

func hfFileIdentity(rawURL string) (repo, revision, file string, ok bool) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", "", false
	}
	path := strings.Trim(u.Path, "/")
	repoPrefix := ""
	if strings.HasPrefix(path, "datasets/") {
		path = strings.TrimPrefix(path, "datasets/")
		repoPrefix = "datasets/"
	}
	marker := "/resolve/"
	if !strings.Contains(path, marker) {
		marker = "/raw/"
	}
	before, after, found := strings.Cut(path, marker)
	if !found || len(strings.Split(before, "/")) != 2 {
		return "", "", "", false
	}
	revision, file, found = strings.Cut(after, "/")
	if !found || revision == "" || file == "" {
		return "", "", "", false
	}
	return repoPrefix + before, revision, file, true
}

func isCommitRevision(revision string) bool {
	if len(revision) != 40 {
		return false
	}
	for _, char := range revision {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}
