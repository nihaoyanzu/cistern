package huggingface

import (
	"encoding/json"
	"net/url"
	"strings"
)

// RepoRef 预取用的仓库引用。
type RepoRef struct {
	RepoType string // models | datasets
	ID       string // owner/repo 或单段 id
	Revision string // 默认 main
}

// SplitRepoFileSelector accepts owner/repo[:path] and owner/repo@revision[:path].
// A directory selector includes all files below that directory.
func SplitRepoFileSelector(raw string) (RepoRef, string, bool) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, err := url.Parse(raw)
		if err != nil {
			return RepoRef{}, "", false
		}
		raw = u.Path
	}
	repo, selector, hasSelector := strings.Cut(raw, ":")
	ref, ok := ParseRepoRef(repo)
	if !ok || (hasSelector && (selector == "" || strings.HasPrefix(selector, "/") || strings.Contains(selector, ".."))) {
		return RepoRef{}, "", false
	}
	return ref, selector, true
}

func MatchesFileSelector(path, selector string) bool {
	if selector == "" {
		return true
	}
	selector = strings.TrimSuffix(selector, "/")
	return path == selector || strings.HasPrefix(path, selector+"/") ||
		(!strings.Contains(selector, "/") && strings.EqualFold(path[strings.LastIndex(path, "/")+1:], selector))
}

// ParseRepoRef 解析 owner/repo、owner/repo@rev、datasets/owner/repo、hf://、Hub URL。
func ParseRepoRef(raw string) (RepoRef, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return RepoRef{}, false
	}
	// 已是制品/API URL → 不走 repo 展开
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, err := url.Parse(raw)
		if err != nil || u.Path == "" {
			return RepoRef{}, false
		}
		return parsePathAsRepo(u.Path, u.Fragment)
	}
	if strings.HasPrefix(raw, "hf://") {
		rest := strings.TrimPrefix(raw, "hf://")
		return parsePathAsRepo("/"+rest, "")
	}
	return parsePathAsRepo("/"+raw, "")
}

func parsePathAsRepo(path, fragment string) (RepoRef, bool) {
	path = normalizePath(path)
	// 去掉 resolve/raw 文件路径，只保留仓库
	for _, marker := range []string{"/resolve/", "/raw/"} {
		if i := strings.Index(path, marker); i > 0 {
			path = path[:i]
			break
		}
	}
	// /api/models/id/... → 取 id
	if strings.HasPrefix(path, "/api/models/") {
		rest := strings.TrimPrefix(path, "/api/models/")
		id, rev := splitIDRevision(rest)
		if id == "" {
			return RepoRef{}, false
		}
		if rev == "" {
			rev = "main"
		}
		return RepoRef{RepoType: "models", ID: id, Revision: rev}, true
	}
	if strings.HasPrefix(path, "/api/datasets/") {
		rest := strings.TrimPrefix(path, "/api/datasets/")
		id, rev := splitIDRevision(rest)
		if id == "" {
			return RepoRef{}, false
		}
		if rev == "" {
			rev = "main"
		}
		return RepoRef{RepoType: "datasets", ID: id, Revision: rev}, true
	}

	repoType := "models"
	if strings.HasPrefix(path, "/datasets/") {
		repoType = "datasets"
		path = strings.TrimPrefix(path, "/datasets/")
	} else {
		path = strings.TrimPrefix(path, "/")
	}
	path = strings.Trim(path, "/")
	if path == "" || strings.Contains(path, " ") {
		return RepoRef{}, false
	}
	// 排除明显非 HF 的路径
	if strings.HasPrefix(path, "v2/") || strings.HasPrefix(path, "simple/") ||
		strings.HasPrefix(path, "packages/") || strings.HasPrefix(path, "sumdb/") {
		return RepoRef{}, false
	}

	id, rev := splitAtRevision(path)
	if id == "" {
		return RepoRef{}, false
	}
	// owner/repo（models）或 datasets 下 1～2 段；拒绝单段裸名以免抢走 PyPI 包名
	parts := strings.Split(id, "/")
	if repoType == "datasets" {
		if len(parts) < 1 || len(parts) > 2 {
			return RepoRef{}, false
		}
	} else if len(parts) != 2 {
		return RepoRef{}, false
	}
	for _, p := range parts {
		if p == "" || strings.ContainsAny(p, "@#?:") {
			return RepoRef{}, false
		}
	}
	// 本平台正规则：拒绝明显异形修订，避免与 Docker digest / Go module@version 重叠
	if strings.HasPrefix(strings.ToLower(rev), "sha256:") {
		return RepoRef{}, false
	}
	if looksLikeGoModuleRevision(parts[0], rev) {
		return RepoRef{}, false
	}
	if rev == "" {
		rev = "main"
	}
	if fragment != "" {
		rev = fragment
	}
	return RepoRef{RepoType: repoType, ID: id, Revision: rev}, true
}

// looksLikeGoModuleRevision：首段含域名点且修订为 v+数字（如 rsc.io/...@v1.5.2）。
func looksLikeGoModuleRevision(firstSeg, rev string) bool {
	if rev == "" || !strings.Contains(firstSeg, ".") {
		return false
	}
	if len(rev) < 2 || rev[0] != 'v' || rev[1] < '0' || rev[1] > '9' {
		return false
	}
	return true
}

// splitIDRevision 从 api 路径尾部剥 tree/revision 等，保留 repo id。
func splitIDRevision(rest string) (id, rev string) {
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return "", ""
	}
	// id 可能是 a/b；其后跟 /tree|/revision|/resolve-cache 等
	for _, sep := range []string{"/tree/", "/revision/", "/raw/", "/resolve/"} {
		if i := strings.Index(rest, sep); i > 0 {
			idPart := rest[:i]
			after := rest[i+len(sep):]
			revPart := after
			if j := strings.Index(after, "/"); j >= 0 {
				revPart = after[:j]
			}
			return idPart, revPart
		}
	}
	return splitAtRevision(rest)
}

func splitAtRevision(s string) (id, rev string) {
	if i := strings.LastIndex(s, "@"); i > 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// TreeAPIURL 构造递归 tree 列表 URL。
func TreeAPIURL(upstream, repoType, repoID, revision string) string {
	base := strings.TrimRight(strings.TrimSpace(upstream), "/")
	if base == "" {
		return ""
	}
	if repoType != "datasets" {
		repoType = "models"
	}
	if revision == "" {
		revision = "main"
	}
	return base + "/api/" + repoType + "/" + repoID + "/tree/" + revision + "?recursive=true"
}

// ResolveFileURL 构造文件 resolve URL。
func ResolveFileURL(upstream, repoType, repoID, revision, filePath string) string {
	base := strings.TrimRight(strings.TrimSpace(upstream), "/")
	if base == "" {
		return ""
	}
	filePath = strings.TrimPrefix(filePath, "/")
	if revision == "" {
		revision = "main"
	}
	if repoType == "datasets" {
		return base + "/datasets/" + repoID + "/resolve/" + revision + "/" + filePath
	}
	return base + "/" + repoID + "/resolve/" + revision + "/" + filePath
}

// TreeEntry Hub tree API 条目。
type TreeEntry struct {
	Type string   `json:"type"`
	Path string   `json:"path"`
	Size int64    `json:"size"`
	OID  string   `json:"oid"`
	LFS  *TreeLFS `json:"lfs"`
}

// TreeLFS LFS 指针信息（oid 为文件内容的 sha256）。
type TreeLFS struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

// EntryDigest 返回可用于内容校验的摘要：
// LFS 文件是 sha256（= LFS oid）；普通文件的 oid 是 git blob 对象 ID（sha1），
// 需要按 git 对象头计算，故加 git-sha1: 前缀区分于普通 sha1(内容)。
func EntryDigest(e TreeEntry) (string, bool) {
	if !strings.EqualFold(e.Type, "file") {
		return "", false
	}
	if e.LFS != nil {
		if d := lowerHexOf(e.LFS.OID, 64); d != "" {
			return d, true
		}
	}
	if d := lowerHexOf(e.OID, 64); d != "" {
		return d, true
	}
	if d := lowerHexOf(e.OID, 40); d != "" {
		return "git-sha1:" + d, true
	}
	return "", false
}

func lowerHexOf(s string, want int) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != want {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return s
}

// ParseFileURL 从 /<repo>/resolve/<rev>/<file>（或 /datasets/…）解析仓库与文件路径。
// 仓库 id 可以是单段（legacy，如 bert-base-uncased）或 owner/repo 两段。
func ParseFileURL(raw string) (RepoRef, string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return RepoRef{}, "", false
	}
	p := raw
	if u, err := url.Parse(raw); err == nil && u.Path != "" {
		p = u.Path
	}
	parts := strings.Split(strings.Trim(normalizePath(p), "/"), "/")
	repoType := "models"
	base := 0
	if len(parts) > 0 && strings.EqualFold(parts[0], "datasets") {
		repoType = "datasets"
		base = 1
	}
	marker := -1
	for i := base; i+2 < len(parts); i++ {
		if parts[i] == "resolve" || parts[i] == "raw" {
			marker = i
			break
		}
	}
	if marker <= base {
		return RepoRef{}, "", false
	}
	id := strings.Join(parts[base:marker], "/")
	rev := parts[marker+1]
	file := strings.Join(parts[marker+2:], "/")
	if id == "" || rev == "" || file == "" {
		return RepoRef{}, "", false
	}
	return RepoRef{RepoType: repoType, ID: id, Revision: rev}, file, true
}

// PinnedRevision 判断 revision 是否是不可变提交号（40/64 位十六进制）。
// 只有不可变的 revision 才能把摘要长期记住，否则上游更新会被旧摘要误判成哈希不符。
func PinnedRevision(revision string) bool {
	revision = strings.TrimSpace(revision)
	if lowerHexOf(revision, 64) != "" {
		return true
	}
	return lowerHexOf(revision, 40) != ""
}

// ParseTreeEntries 解析 tree JSON（数组）。
func ParseTreeEntries(body []byte) ([]TreeEntry, error) {
	var entries []TreeEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// FilePathsFromTree 仅返回 type=file 的路径。
func FilePathsFromTree(entries []TreeEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.EqualFold(e.Type, "file") && e.Path != "" {
			out = append(out, e.Path)
		}
	}
	return out
}
