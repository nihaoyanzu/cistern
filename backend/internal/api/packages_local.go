package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/nihaoyanzu/cistern/internal/cache"
	dockerhandler "github.com/nihaoyanzu/cistern/internal/handlers/docker"
	goproxyhandler "github.com/nihaoyanzu/cistern/internal/handlers/goproxy"
	hfhandler "github.com/nihaoyanzu/cistern/internal/handlers/huggingface"
	mavenhandler "github.com/nihaoyanzu/cistern/internal/handlers/maven"
	npmhandler "github.com/nihaoyanzu/cistern/internal/handlers/npm"
	pypihandler "github.com/nihaoyanzu/cistern/internal/handlers/pypi"
	"github.com/nihaoyanzu/cistern/internal/platid"
)

type localItem struct {
	Name     string
	Version  string
	Filename string
	Type     string
	Entry    cache.Entry
}

func normalizePlatformQuery(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", "pypi":
		return "pypi"
	case "huggingface", "hf":
		return "huggingface"
	case "goproxy", "go":
		return "goproxy"
	case "docker":
		return "docker"
	case "maven":
		return "maven"
	case "npm":
		return "npm"
	default:
		return p
	}
}

func entryBelongsToPlatform(e cache.Entry, platform string) bool {
	return platid.Belongs(platform, e.Key, e.SourceURL, e.Kind)
}

// platformOfEntry 与缓存列表 / Stats.by_platform 同源归属。
func platformOfEntry(e cache.Entry) string {
	return platid.Of(e.Key, e.SourceURL, e.Kind)
}

func localIdentity(platform string, e cache.Entry) (name, version, filename, typ string, ok bool) {
	src := strings.TrimSpace(e.SourceURL)
	key := e.Key
	typ = e.Kind
	if typ == "" {
		typ = "other"
	}
	filename = path.Base(src)
	if filename == "." || filename == "/" {
		filename = key
	}

	switch platform {
	case "huggingface":
		if u, err := url.Parse(src); err == nil && u.Path != "" {
			if ref, parsed := hfhandler.ParseRepoRef(u.Path); parsed {
				name = ref.ID
				if ref.RepoType == "datasets" || strings.HasPrefix(strings.Trim(u.Path, "/"), "datasets/") {
					name = "datasets/" + ref.ID
				}
				version = ref.Revision
				ok = name != ""
				return
			}
			// /owner/repo/resolve/...
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) >= 2 {
				if parts[0] == "datasets" && len(parts) >= 3 {
					name = "datasets/" + parts[1] + "/" + parts[2]
				} else if parts[0] == "api" {
					// /api/models/owner/repo/tree/...
					if len(parts) >= 4 && (parts[1] == "models" || parts[1] == "datasets") {
						name = parts[2] + "/" + parts[3]
						if parts[1] == "datasets" {
							name = "datasets/" + name
						}
					}
				} else {
					name = parts[0] + "/" + parts[1]
				}
				ok = name != ""
				return
			}
		}
		return
	case "goproxy":
		if u, err := url.Parse(src); err == nil {
			p := strings.Trim(u.Path, "/")
			// /module/@v/version.zip
			if i := strings.Index(p, "/@v/"); i > 0 {
				name = p[:i]
				rest := p[i+4:]
				version = strings.TrimSuffix(strings.TrimSuffix(rest, ".zip"), ".info")
				version = strings.TrimSuffix(version, ".mod")
				ok = name != ""
				return
			}
			if ref, parsed := goproxyhandler.ParseModuleRef(src); parsed {
				name = ref.Path
				version = ref.Version
				ok = true
				return
			}
		}
		return
	case "docker":
		if u, err := url.Parse(src); err == nil {
			if repo, ref, okm := dockerhandler.ParseManifestPath(u.Path); okm {
				name = repo
				version = ref
				ok = true
				return
			}
			if repo, dig, okb := dockerhandler.ParseBlobPath(u.Path); okb {
				name = repo
				version = dig
				typ = "blob"
				ok = true
				return
			}
		}
		if strings.HasPrefix(key, "docker:blob:") {
			name = "blob"
			version = strings.TrimPrefix(key, "docker:blob:")
			ok = true
			return
		}
		return
	case "maven":
		if u, err := url.Parse(src); err == nil && u.Path != "" {
			g, a, ver, isMeta, okm := mavenhandler.LayoutIdentity(u.Path)
			if okm {
				name = g + ":" + a
				version = ver
				if isMeta {
					typ = "index"
				}
				ok = true
				return
			}
		}
		if c, parsed := mavenhandler.ParseCoordinate(src); parsed {
			name = c.GroupID + ":" + c.ArtifactID
			version = c.Version
			ok = true
			return
		}
		return
	case "npm":
		if u, err := url.Parse(src); err == nil {
			p := u.Path
			if npmhandler.IsTarballPath(p) {
				// /pkg/-/pkg-ver.tgz or /@scope/pkg/-/pkg-ver.tgz
				base := path.Base(p)
				name = npmNameFromTarballPath(p)
				version = npmVersionFromFilename(base)
				ok = name != ""
				return
			}
			segs := strings.Split(strings.Trim(p, "/"), "/")
			if len(segs) >= 1 {
				if strings.HasPrefix(segs[0], "@") && len(segs) >= 2 {
					name = segs[0] + "/" + segs[1]
				} else {
					name = segs[0]
				}
				ok = name != ""
				return
			}
		}
		return
	default:
		info, ok2 := entryArtifact(e)
		if !ok2 {
			return
		}
		return info.Name, info.Version, info.Filename, info.Type, true
	}
}

func npmNameFromTarballPath(p string) string {
	p = strings.Trim(p, "/")
	if i := strings.Index(p, "/-/"); i > 0 {
		return p[:i]
	}
	return ""
}

// npmVersionFromFilename 从 tarball 文件名取版本。
// npm 约定为 <name>-<version>.tgz，且 name 自身可含连字符，
// 因此从右往左找「第一个能解析成合法 semver 的后缀」，而不是简单取最后一个 - 之后的部分
// （否则 1.0.0-beta.1 会被截成 beta.1）。
func npmVersionFromFilename(base string) string {
	base = strings.TrimSuffix(base, ".tgz")
	parts := strings.Split(base, "-")
	for i := 1; i < len(parts); i++ {
		candidate := strings.Join(parts[i:], "-")
		if looksLikeSemver(candidate) {
			return candidate
		}
	}
	return ""
}

// looksLikeSemver 判断字符串是否以数字开头且只含版本号允许的字符。
func looksLikeSemver(v string) bool {
	if v == "" || v[0] < '0' || v[0] > '9' {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case c == '.' || c == '-' || c == '+':
		default:
			return false
		}
	}
	return true
}

func (s *Server) listLocalPlatformPackages(platform, q string, page, pageSize int) (out []packageSummary, total int) {
	q = strings.ToLower(strings.TrimSpace(q))
	type agg struct {
		sum        packageSummary
		versionSet map[string]struct{}
	}
	byName := map[string]*agg{}

	for _, e := range s.cache.List() {
		if !entryBelongsToPlatform(e, platform) {
			continue
		}
		name, ver, _, typ, ok := localIdentity(platform, e)
		if !ok || name == "" {
			continue
		}
		a, exists := byName[name]
		if !exists {
			a = &agg{
				sum:        packageSummary{Name: name, Cached: true},
				versionSet: map[string]struct{}{},
			}
			byName[name] = a
		}
		la := e.LastAccess.Format("2006-01-02 15:04:05")
		if a.sum.LastAccess == "" || la > a.sum.LastAccess {
			a.sum.LastAccess = la
		}
		isIndex := e.Kind == "index" || typ == "index"
		if isIndex {
			a.sum.HasIndex = true
			// Docker manifest 的 reference 即 tag/digest；其它平台 index 不计版本
			if platform == "docker" && ver != "" {
				a.versionSet[ver] = struct{}{}
			}
			continue
		}
		a.sum.FileCount++
		a.sum.TotalSize += e.Size
		// Docker blob 层的 digest 不是镜像版本
		if platform == "docker" && (typ == "blob" || strings.HasPrefix(ver, "sha256:")) {
			continue
		}
		if ver != "" {
			a.versionSet[ver] = struct{}{}
		}
	}

	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	names = rankNameMatches(names, q)
	total = len(names)
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = defaultPackagePageSize
	}
	start := (page - 1) * pageSize
	if start >= total {
		return []packageSummary{}, total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	out = make([]packageSummary, 0, end-start)
	for _, name := range names[start:end] {
		a := byName[name]
		vers := make([]string, 0, len(a.versionSet))
		for v := range a.versionSet {
			vers = append(vers, v)
		}
		a.sum.Versions = finalizeLocalVersions(platform, vers)
		out = append(out, a.sum)
	}
	return out, total
}

func (s *Server) getLocalPlatformPackage(platform, name string) map[string]any {
	name = strings.TrimSpace(name)
	localFiles := make([]packageFile, 0)
	var totalSize int64
	var packageCount int
	versionSet := map[string]struct{}{}
	var hasIndex bool

	for _, e := range s.cache.List() {
		if !entryBelongsToPlatform(e, platform) {
			continue
		}
		n, ver, filename, typ, ok := localIdentity(platform, e)
		if !ok || !localNameEqual(platform, n, name) {
			continue
		}
		isIndex := e.Kind == "index" || typ == "index"
		if isIndex {
			hasIndex = true
			if platform == "docker" && ver != "" {
				versionSet[ver] = struct{}{}
			}
			if platform == "huggingface" {
				continue
			}
		} else {
			packageCount++
			if ver != "" && !(platform == "docker" && (typ == "blob" || strings.HasPrefix(ver, "sha256:"))) {
				versionSet[ver] = struct{}{}
			}
		}
		pf := packageFile{
			Key:         e.Key,
			Filename:    filename,
			Version:     ver,
			Type:        typ,
			Size:        e.Size,
			SourceURL:   e.SourceURL,
			ContentType: e.ContentType,
			CreatedAt:   e.CreatedAt.Format("2006-01-02 15:04:05"),
			LastAccess:  e.LastAccess.Format("2006-01-02 15:04:05"),
			TTLSeconds:  e.TTLSeconds,
			Kind:        e.Kind,
		}
		localFiles = append(localFiles, pf)
		totalSize += e.Size
	}

	versions := make([]string, 0, len(versionSet))
	for v := range versionSet {
		versions = append(versions, v)
	}
	versions = finalizeLocalVersions(platform, versions)
	sort.Slice(localFiles, func(i, j int) bool {
		if localFiles[i].Version == localFiles[j].Version {
			return localFiles[i].Filename < localFiles[j].Filename
		}
		return localFiles[i].Version > localFiles[j].Version
	})

	return map[string]any{
		"name":           name,
		"platform":       platform,
		"versions":       versions,
		"index_versions": []string{},
		"files":          localFiles,
		"file_count":     len(localFiles),
		"package_count":  packageCount,
		"total_size":     totalSize,
		"has_index":      hasIndex,
		"cached":         packageCount > 0 || hasIndex,
		"upstream":       nil,
		"upstream_error": "",
	}
}

// rankNameMatches 过滤并按 精确 > 前缀 > 包含 排序，同一档内按字典序。
// 与 PyPI 目录检索的排序保持一致，避免本地平台只会给出纯字母序。
func rankNameMatches(names []string, q string) []string {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		sort.Strings(names)
		return names
	}
	var exact, prefix, contains []string
	for _, name := range names {
		lower := strings.ToLower(name)
		switch {
		case lower == q:
			exact = append(exact, name)
		case strings.HasPrefix(lower, q):
			prefix = append(prefix, name)
		case strings.Contains(lower, q):
			contains = append(contains, name)
		}
	}
	sort.Strings(prefix)
	sort.Strings(contains)
	out := make([]string, 0, len(exact)+len(prefix)+len(contains))
	out = append(out, exact...)
	out = append(out, prefix...)
	out = append(out, contains...)
	return out
}

type deletePackagesRequest struct {
	Platform string   `json:"platform"`
	Names    []string `json:"names"`
}

// deletePackages 按「包名」批量删除缓存：一次勾选多个包，删掉它们的全部文件与索引，
// 不必前端先拉详情再逐 key 删除。共享 blob（Docker 层）也一并清掉，缺失时按需回源。
func (s *Server) deletePackages(w http.ResponseWriter, r *http.Request) {
	var req deletePackagesRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	platform := normalizePlatformQuery(req.Platform)
	if strings.TrimSpace(req.Platform) == "" {
		http.Error(w, "platform is required", http.StatusBadRequest)
		return
	}
	want := map[string]struct{}{}
	for _, raw := range req.Names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		want[name] = struct{}{}
	}
	if len(want) == 0 || len(want) > 200 {
		http.Error(w, "names must contain 1 to 200 packages", http.StatusBadRequest)
		return
	}
	deleted, missing := 0, 0
	removedKeys := make([]string, 0)
	for _, e := range s.cache.List() {
		if !entryBelongsToPlatform(e, platform) {
			continue
		}
		name, _, _, _, ok := localIdentity(platform, e)
		if !ok || name == "" {
			continue
		}
		hit := false
		for target := range want {
			if localNameEqual(platform, name, target) {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		removed, err := s.dropCacheEntry(e.Key, e.CreatedAt)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if removed {
			deleted++
			removedKeys = append(removedKeys, e.Key)
		} else {
			missing++
		}
	}
	s.pruneVerifyReport(removedKeys)
	writeJSON(w, http.StatusOK, map[string]int{"deleted": deleted, "missing": missing, "packages": len(want)})
}

func localNameEqual(platform, a, b string) bool {
	if platform == "pypi" {
		return pypihandler.NormalizeName(a) == pypihandler.NormalizeName(b)
	}
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// finalizeLocalVersions Docker：有 tag 时不把 digest 当版本（同内容常被 tag+digest 各缓存一份）；仅 digest 拉取时才保留。
func finalizeLocalVersions(platform string, vers []string) []string {
	if platform == "huggingface" {
		out := make([]string, 0, len(vers))
		for _, version := range vers {
			if !isHFCommit(version) {
				out = append(out, version)
			}
		}
		sort.Strings(out)
		return out
	}
	if platform != "docker" {
		sort.Strings(vers)
		return vers
	}
	tags := make([]string, 0, len(vers))
	digests := make([]string, 0, len(vers))
	for _, v := range vers {
		if strings.HasPrefix(v, "sha256:") {
			digests = append(digests, v)
		} else if v != "" {
			tags = append(tags, v)
		}
	}
	if len(tags) > 0 {
		sort.Strings(tags)
		return tags
	}
	sort.Strings(digests)
	return digests
}

func isHFCommit(version string) bool {
	if len(version) != 40 {
		return false
	}
	for _, char := range version {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}
