package npm

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// LookLikeLockfile 粗判粘贴内容是否为 npm / pnpm lockfile。
func LookLikeLockfile(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "{") {
		low := strings.ToLower(s[:min(len(s), 800)])
		return strings.Contains(low, `"lockfileversion"`) ||
			(strings.Contains(low, `"packages"`) && strings.Contains(low, `"node_modules/`)) ||
			(strings.Contains(low, `"dependencies"`) && strings.Contains(low, `"resolved"`))
	}
	// pnpm-lock.yaml
	head := s
	if len(head) > 400 {
		head = head[:400]
	}
	low := strings.ToLower(head)
	return strings.Contains(low, "lockfileversion:") ||
		(strings.Contains(low, "packages:") && (strings.Contains(low, "resolution:") || strings.Contains(low, "specifier:")))
}

// ParseLockfile 从 package-lock.json / npm-shrinkwrap.json / pnpm-lock.yaml 提取 tarball URL。
// 返回 urls 与跳过说明（无法解析的条目简述）。
func ParseLockfile(text string) (urls []string, skipped []string) {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(s, "{") {
		return parsePackageLockJSON(s)
	}
	return parsePnpmLockYAML(s)
}

func parsePackageLockJSON(s string) ([]string, []string) {
	var root map[string]any
	if err := json.Unmarshal([]byte(s), &root); err != nil {
		return nil, []string{"package-lock.json 解析失败"}
	}
	seen := map[string]struct{}{}
	var urls []string
	var skipped []string
	add := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" {
			return
		}
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			skipped = append(skipped, u)
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		urls = append(urls, u)
	}

	// v2/v3: packages
	if pkgs, ok := root["packages"].(map[string]any); ok {
		for key, raw := range pkgs {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if key == "" {
				continue
			}
			if resolved, _ := m["resolved"].(string); resolved != "" {
				add(resolved)
				continue
			}
			// 无 resolved：用 version + 路径推断包名
			ver, _ := m["version"].(string)
			if ver == "" {
				continue
			}
			name := packageNameFromNodeModulesKey(key)
			if name == "" {
				continue
			}
			if u := ReconstructTarballURL(name, ver); u != "" {
				add(u)
			}
		}
	}

	// v1: 嵌套 dependencies
	if deps, ok := root["dependencies"].(map[string]any); ok {
		walkLockDeps(deps, add)
	}

	return urls, skipped
}

func walkLockDeps(deps map[string]any, add func(string)) {
	for _, raw := range deps {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if resolved, _ := m["resolved"].(string); resolved != "" {
			add(resolved)
		}
		if nested, ok := m["dependencies"].(map[string]any); ok {
			walkLockDeps(nested, add)
		}
	}
}

func packageNameFromNodeModulesKey(key string) string {
	key = strings.TrimSpace(key)
	if i := strings.LastIndex(key, "node_modules/"); i >= 0 {
		key = key[i+len("node_modules/"):]
	}
	key = strings.TrimPrefix(key, "node_modules/")
	if key == "" || strings.Contains(key, "/") && !strings.HasPrefix(key, "@") {
		// 嵌套且非 scoped 的复杂路径跳过
		if strings.Count(key, "/") > 1 {
			return ""
		}
	}
	return key
}

// ReconstructTarballURL 按官方 path 布局拼 tarball（仅改 host 由代理完成前的上游 URL）。
func ReconstructTarballURL(name, version string) string {
	name = strings.TrimSpace(name)
	version = strings.TrimSpace(version)
	if name == "" || version == "" {
		return ""
	}
	base := "https://registry.npmmirror.com"
	fileName := name
	if i := strings.LastIndex(name, "/"); i >= 0 {
		fileName = name[i+1:]
	}
	// scoped: /@scope/pkg/-/pkg-ver.tgz
	path := "/" + name + "/-/" + fileName + "-" + version + ".tgz"
	return base + path
}

var (
	// 包头必须恰好缩进两格，且首字符不能再看成缩进，避免把
	// `    engines:` / `    peerDependencies:` 之类的子字段误当成包。
	// 续行只取 4 空格以上的行，不用 dotall，避免跨过空行吞掉下一个包。
	pnpmPkgHeaderRe = regexp.MustCompile(`(?m)^ {2}(?:'([^']+)'|"([^"]+)"|([^ \n:][^:\n]*)): *$`)
	pnpmBlockRe     = regexp.MustCompile(`(?m)^ {2}(?:'([^']+)'|"([^"]+)"|([^ \n:][^:\n]*)):[^\n]*\n((?: {4}[^\n]*\n)*)`)
)

func parsePnpmLockYAML(s string) ([]string, []string) {
	seen := map[string]struct{}{}
	var urls []string
	var skipped []string
	add := func(u string) {
		u = strings.TrimSpace(u)
		u = strings.Trim(u, `"'`)
		if u == "" {
			return
		}
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			skipped = append(skipped, u)
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		urls = append(urls, u)
	}

	// 逐块扫描 2 空格缩进的包条目，块内查找 tarball / resolution。
	for _, m := range pnpmBlockRe.FindAllStringSubmatch(s, -1) {
		key := firstNonEmpty(m[1], m[2], m[3])
		body := m[4]
		if tb := findYAMLValue(body, "tarball"); tb != "" {
			add(tb)
			continue
		}
		// importer / settings 等非包条目没有 resolution，直接跳过，
		// 避免把依赖声明误当成可下载包。
		if findYAMLValue(body, "resolution") == "" && !strings.Contains(body, "resolution:") {
			continue
		}
		name, ver := splitPnpmPackageKey(key)
		if name == "" || ver == "" {
			if key != "" {
				skipped = append(skipped, key)
			}
			continue
		}
		if u := ReconstructTarballURL(name, ver); u != "" {
			add(u)
		} else {
			skipped = append(skipped, key)
		}
	}

	if len(urls) > 0 {
		return urls, skipped
	}

	// 回退：扫 packages 段下的 key（无 resolution 的旧 lockfile）
	inPackages := false
	for _, line := range strings.Split(s, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "packages:" {
			inPackages = true
			continue
		}
		if inPackages && len(line) > 0 && line[0] != ' ' && line[0] != '\t' && strings.HasSuffix(trim, ":") {
			// 顶层下一节
			break
		}
		if !inPackages {
			continue
		}
		if m := pnpmPkgHeaderRe.FindStringSubmatch(line); m != nil {
			key := firstNonEmpty(m[1], m[2], m[3])
			name, ver := splitPnpmPackageKey(key)
			if name != "" && ver != "" {
				if u := ReconstructTarballURL(name, ver); u != "" {
					add(u)
				}
			}
		}
	}
	return urls, skipped
}

func findYAMLValue(text, key string) string {
	re := regexp.MustCompile(`(?m)(?:^|,|\n)\s*` + regexp.QuoteMeta(key) + `:\s*(\S+)`)
	m := re.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	return strings.Trim(m[1], `"'`)
}

func splitPnpmPackageKey(key string) (name, version string) {
	key = strings.TrimSpace(key)
	key = strings.Trim(key, `"'`)
	// 形式: /lodash@4.17.21 或 lodash@4.17.21 或 /@babel/core@7.0.0(@babel/...)
	// 旧版 v5 也可能出现 /lodash/4.17.21 形式。
	key = strings.TrimPrefix(key, "/")
	// 去掉 peer 后缀 (@...)
	if i := strings.Index(key, "("); i >= 0 {
		key = key[:i]
	}
	if strings.HasPrefix(key, "@") {
		// @scope/name@version；旧版也可能是 @scope/name/1.2.3
		if i := strings.LastIndex(key, "@"); i > 0 {
			name, version = key[:i], key[i+1:]
		} else if i := strings.LastIndex(key, "/"); i > 2 {
			name, version = key[:i], key[i+1:]
		}
	} else if i := strings.LastIndex(key, "@"); i > 0 {
		name, version = key[:i], key[i+1:]
	} else if i := strings.LastIndex(key, "/"); i > 0 {
		// /name/1.2.3（pnpm v5）：最后一段为版本
		if numericVersion(key[i+1:]) {
			name, version = key[:i], key[i+1:]
		}
	}
	if !looksLikePackageName(name) || version == "" {
		return "", ""
	}
	return name, version
}

// numericVersion 粗略判断一段文本是否以数字版本号开头（1、1.2.3、1.0.0-beta）。
func numericVersion(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	return s[0] >= '0' && s[0] <= '9'
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// NormalizeResolvedURL 将 lockfile 里的 resolved 规范为可下载绝对 URL。
func NormalizeResolvedURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		if u, err := url.Parse(raw); err == nil {
			return u.String()
		}
		return raw
	}
	return ""
}
