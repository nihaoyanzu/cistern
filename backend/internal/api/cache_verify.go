package api

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/blake2b"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/gitsha1"
	mavenhandler "github.com/nihaoyanzu/cistern/internal/handlers/maven"
	pypihandler "github.com/nihaoyanzu/cistern/internal/handlers/pypi"
)

// cacheVerifyItem 单条缓存文件的校验结果。字段名沿用 PyPI 时期的 JSON，
// 非 PyPI 模块复用同一套（expected 里可能是 sha256 hex，也可能是 npm 的 SRI）。
type cacheVerifyItem struct {
	Key               string    `json:"key"`
	Platform          string    `json:"platform"`
	Name              string    `json:"name,omitempty"`
	Version           string    `json:"version,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	Filename          string    `json:"filename"`
	SourceURL         string    `json:"source_url"`
	Size              int64     `json:"size"`
	ExpectedSHA256    string    `json:"expected_sha256,omitempty"`
	ActualSHA256      string    `json:"actual_sha256,omitempty"`
	Status            string    `json:"status"` // valid | invalid | unverified | missing | duplicate | reference_conflict
	DuplicateOf       string    `json:"duplicate_of,omitempty"`
	DuplicateName     string    `json:"duplicate_name,omitempty"`
	DuplicateSource   string    `json:"duplicate_source,omitempty"`
	ContentConflict   bool      `json:"content_conflict,omitempty"`
	RecommendedDelete bool      `json:"recommended_delete,omitempty"`
	Error             string    `json:"error,omitempty"`
}

type cacheVerifyReport struct {
	State       string            `json:"state"` // idle | running | completed | cancelled
	Platform    string            `json:"platform,omitempty"`
	StartedAt   time.Time         `json:"started_at,omitempty"`
	FinishedAt  time.Time         `json:"finished_at,omitempty"`
	Total       int               `json:"total"`
	Scanned     int               `json:"scanned"`
	IssueTotal  int               `json:"issue_total"`
	Page        int               `json:"page"`
	PageSize    int               `json:"page_size"`
	Recoverable int64             `json:"recoverable_bytes"`
	Items       []cacheVerifyItem `json:"items"`
}

func (s *Server) getCacheVerify(w http.ResponseWriter, r *http.Request) {
	page := parsePositiveInt(r.URL.Query().Get("page"), 1)
	pageSize := parsePositiveInt(r.URL.Query().Get("page_size"), 50)
	if pageSize > 100 {
		pageSize = 100
	}
	if page > 1_000_000 {
		page = 1_000_000
	}
	onlyIssues := r.URL.Query().Get("issues") == "1"
	s.verifyMu.RLock()
	report := s.verifyReport
	pageItems := make([]cacheVerifyItem, 0, pageSize)
	start := (page - 1) * pageSize
	seen := 0
	for _, item := range report.Items {
		if onlyIssues && item.Status == "valid" {
			continue
		}
		if seen >= start && len(pageItems) < pageSize {
			pageItems = append(pageItems, item)
		}
		seen++
		if len(pageItems) == pageSize {
			break
		}
	}
	s.verifyMu.RUnlock()
	if report.State == "" {
		report.State = "idle"
	}
	report.Page = page
	report.PageSize = pageSize
	report.Items = pageItems
	writeJSON(w, http.StatusOK, report)
}

// getCacheVerifyKeys 返回所有问题条目（或仅建议删除的）key，供前端「全选所有问题」。
// 报告可能有上千条，逐页拉完整报告只为拼 key 太浪费；这里只回 key/大小/创建时间。
func (s *Server) getCacheVerifyKeys(w http.ResponseWriter, r *http.Request) {
	suggested := r.URL.Query().Get("suggested") == "1"
	s.verifyMu.RLock()
	state := s.verifyReport.State
	items := make([]cacheVerifyItem, 0, s.verifyReport.IssueTotal)
	for _, item := range s.verifyReport.Items {
		if item.Status == "valid" {
			continue
		}
		if suggested && !item.RecommendedDelete {
			continue
		}
		items = append(items, cacheVerifyItem{
			Key:               item.Key,
			Platform:          item.Platform,
			CreatedAt:         item.CreatedAt,
			Size:              item.Size,
			RecommendedDelete: item.RecommendedDelete,
		})
	}
	s.verifyMu.RUnlock()
	if state == "" {
		state = "idle"
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": state, "keys": items, "total": len(items)})
}

// verifyPlatformFilter 归一化平台过滤参数，空/unknown 表示全部模块。
func verifyPlatformFilter(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" || p == "all" || p == "*" {
		return ""
	}
	return normalizePlatformQuery(p)
}

func (s *Server) startCacheVerify(w http.ResponseWriter, r *http.Request) {
	platform := verifyPlatformFilter(r.URL.Query().Get("platform"))
	s.verifyMu.Lock()
	if s.verifyReport.State == "running" {
		s.verifyMu.Unlock()
		http.Error(w, "cache verification already running", http.StatusConflict)
		return
	}
	entries := make([]cache.Entry, 0)
	for _, entry := range s.cache.List() {
		if entry.Kind != "package" {
			continue
		}
		// 校验副文件（.sha1/.md5/.sha256/.sha512）自身没有可信摘要，
		// 历史版本可能把它们当制品缓存过；扫描时直接跳过，避免报成"无可信哈希"。
		_, _, sumName, _, _ := localIdentity(platformOfEntry(entry), entry)
		if sumName == "" {
			sumName = path.Base(entry.SourceURL)
		}
		if mavenhandler.IsChecksumPath("/" + sumName) {
			continue
		}
		if platform != "" && platformOfEntry(entry) != platform {
			continue
		}
		entries = append(entries, entry)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.verifyCancel = cancel
	s.verifyReport = cacheVerifyReport{State: "running", Platform: platform, StartedAt: time.Now(), Total: len(entries), Items: []cacheVerifyItem{}}
	s.verifyMu.Unlock()

	roots := s.currentUpstreamRoots()
	go s.runCacheVerify(ctx, entries, roots)
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "total": len(entries), "platform": platform})
}

// currentUpstreamRoots 各模块当前回源根（重复文件优先保留当前上游的副本）。
func (s *Server) currentUpstreamRoots() map[string]string {
	cfg := s.cfg.Get()
	roots := make(map[string]string, len(cfg.Platforms))
	for name, pc := range cfg.Platforms {
		root := strings.TrimRight(strings.TrimSpace(pc.FileUpstream), "/")
		if root == "" {
			root = strings.TrimRight(strings.TrimSpace(pc.Upstream), "/")
		}
		if root != "" {
			roots[name] = root
		}
	}
	return roots
}

func (s *Server) cancelCacheVerify(w http.ResponseWriter, _ *http.Request) {
	s.verifyMu.RLock()
	cancel := s.verifyCancel
	running := s.verifyReport.State == "running"
	s.verifyMu.RUnlock()
	if running && cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": running})
}

func (s *Server) runCacheVerify(ctx context.Context, entries []cache.Entry, roots map[string]string) {
	items := make([]cacheVerifyItem, 0, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		item := s.verifyCacheEntry(ctx, entry)
		items = append(items, item)
		s.verifyMu.Lock()
		s.verifyReport.Scanned = len(items)
		s.verifyMu.Unlock()
	}
	classifyVerifyDuplicates(items, entries, roots)
	var recoverable int64
	issueTotal := 0
	for _, item := range items {
		if item.Status != "valid" {
			issueTotal++
		}
		if item.RecommendedDelete && item.Status != "missing" {
			recoverable += item.Size
		}
	}
	s.verifyMu.Lock()
	s.verifyReport.Items = items
	s.verifyReport.IssueTotal = issueTotal
	s.verifyReport.Recoverable = recoverable
	s.verifyReport.FinishedAt = time.Now()
	if ctx.Err() != nil {
		s.verifyReport.State = "cancelled"
	} else {
		s.verifyReport.State = "completed"
	}
	s.verifyCancel = nil
	s.verifyMu.Unlock()
}

// verifyCacheEntry 整文件重算摘要，与「索引声明 > 入库摘要 > 上游声明」中最可信的期望比对。
func (s *Server) verifyCacheEntry(ctx context.Context, entry cache.Entry) cacheVerifyItem {
	platform := platformOfEntry(entry)
	name, version, filename, _, _ := localIdentity(platform, entry)
	if filename == "" {
		filename = path.Base(entry.SourceURL)
	}
	if filename == "." || filename == "/" || filename == "" {
		filename = entry.Key
	}
	item := cacheVerifyItem{
		Key:       entry.Key,
		Platform:  platform,
		Name:      name,
		Version:   version,
		CreatedAt: entry.CreatedAt,
		Filename:  filename,
		SourceURL: entry.SourceURL,
		Size:      entry.Size,
	}

	indexDigest := normalizeDigest(downloader.LookupDigest(entry.SourceURL))
	storedDigest := normalizeDigest(entry.Digest)
	upstreamDigest := normalizeDigest(entry.UpstreamDigest)
	item.ExpectedSHA256 = indexDigest
	if item.ExpectedSHA256 == "" {
		item.ExpectedSHA256 = storedDigest
	}
	if item.ExpectedSHA256 == "" {
		item.ExpectedSHA256 = upstreamDigest
	}
	// PyPI 下载地址 /packages/ab/cd/<60 hex>/ 的目录就是文件内容的 blake2b-256。
	// 索引摘要没学到（客户端走本地索引缓存/直链下载）时，它仍能证伪损坏文件。
	if item.ExpectedSHA256 == "" && platform == "pypi" {
		if d, ok := pypihandler.PathContentDigest(entry.SourceURL); ok {
			item.ExpectedSHA256 = d
		}
	}

	current, file, ok := s.cache.OpenStale(entry.Key)
	if !ok {
		item.Status = "missing"
		item.RecommendedDelete = true
		return item
	}
	defer file.Close()
	item.Size = current.Size
	if info, err := file.Stat(); err != nil || info.Size() != current.Size {
		item.Status = "invalid"
		item.RecommendedDelete = true
		return item
	}

	h256 := sha256.New()
	h512 := sha512.New()
	h1 := sha1.New()
	writers := []io.Writer{h256, h512, h1}
	var blake hash.Hash
	if strings.HasPrefix(item.ExpectedSHA256, "blake2b:") {
		if b, err := blake2b.New256(nil); err == nil {
			blake = b
			writers = append(writers, blake)
		}
	}
	// HF 非 LFS 文件的期望摘要是 git blob 对象 ID：先写对象头，再写正文
	var hgit hash.Hash
	if strings.HasPrefix(item.ExpectedSHA256, "git-sha1:") {
		g := sha1.New()
		gitsha1.WriteHeader(g, current.Size)
		hgit = g
		writers = append(writers, g)
	}
	w := io.MultiWriter(writers...)
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			item.Status = "cancelled"
			return item
		}
		n, err := file.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			item.Status = "missing"
			item.Error = err.Error()
			item.RecommendedDelete = true
			return item
		}
	}
	item.ActualSHA256 = hex.EncodeToString(h256.Sum(nil))
	actual512 := base64.StdEncoding.EncodeToString(h512.Sum(nil))
	actualSHA1 := hex.EncodeToString(h1.Sum(nil))
	actualBlake := ""
	if blake != nil {
		actualBlake = hex.EncodeToString(blake.Sum(nil))
	}
	actualGitSHA1 := ""
	if hgit != nil {
		actualGitSHA1 = hex.EncodeToString(hgit.Sum(nil))
	}

	// 不同算法的摘要不能直接比大小；只在两边同算法且值不同时判 reference_conflict
	if digestConflict(indexDigest, storedDigest) {
		item.Status = "reference_conflict"
		return item
	}
	switch {
	case item.ExpectedSHA256 == "":
		item.Status = "unverified"
	case digestMatches(item.ExpectedSHA256, item.ActualSHA256, actual512, actualSHA1, actualBlake, actualGitSHA1):
		item.Status = "valid"
		s.backfillVerifiedDigest(platform, entry, indexDigest, storedDigest, item.ActualSHA256)
	default:
		item.Status = "invalid"
		item.RecommendedDelete = true
	}
	return item
}

// backfillVerifiedDigest 把「本次扫描已用可信期望校验通过」的 sha256 写回条目，
// 下次命中校验/扫描/跨源复用即可直接用，不必再依赖索引页或内容寻址路径。
// 只补空值，不覆盖已有摘要，避免把历史校验结果改写掉。
func (s *Server) backfillVerifiedDigest(platform string, entry cache.Entry, indexDigest, storedDigest, actual string) {
	if s.cache == nil || actual == "" || storedDigest != "" {
		return
	}
	if err := s.cache.SetDigest(entry.Key, actual); err != nil {
		return
	}
	// 内容寻址 URL 的内容不会变，可以把 sha256 记进摘要表，换镜像后直接复用同一份文件；
	// HF/npm 等可变 URL 不这么做，否则上游更新会被旧摘要误判成哈希不符。
	if platform == "pypi" && indexDigest == "" {
		if _, ok := pypihandler.PathContentDigest(entry.SourceURL); ok {
			downloader.RememberDigest(entry.SourceURL, actual)
		}
	}
}

// normalizeDigest 保留裸 sha256 hex、SRI（sha256-/sha512-）与 sha1:/blake2b: 前缀；其它形式视为无摘要。
func normalizeDigest(value string) string {
	value = strings.TrimSpace(value)
	if len(value) == 64 {
		if _, err := hex.DecodeString(value); err == nil {
			return strings.ToLower(value)
		}
		return ""
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(value, "sha256-") || strings.HasPrefix(value, "sha512-") ||
		strings.HasPrefix(lower, "sha1:") || strings.HasPrefix(lower, "blake2b:") ||
		strings.HasPrefix(lower, "git-sha1:") {
		return value
	}
	return ""
}

func digestConflict(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if len(a) != 64 || len(b) != 64 {
		return false
	}
	return !strings.EqualFold(a, b)
}

func digestMatches(expected, actualHex, actual512B64, actualSHA1, actualBlake2b, actualGitSHA1 string) bool {
	switch {
	case strings.HasPrefix(strings.ToLower(expected), "git-sha1:"):
		// git blob 对象 ID：sha1("blob <size>\0" + 内容)，与普通 sha1(内容) 不同
		return strings.EqualFold(strings.TrimPrefix(strings.ToLower(expected), "git-sha1:"), actualGitSHA1)
	case strings.HasPrefix(strings.ToLower(expected), "sha1:"):
		return strings.EqualFold(strings.TrimPrefix(strings.ToLower(expected), "sha1:"), actualSHA1)
	case strings.HasPrefix(strings.ToLower(expected), "blake2b:"):
		return strings.EqualFold(strings.TrimPrefix(strings.ToLower(expected), "blake2b:"), actualBlake2b)
	case strings.HasPrefix(expected, "sha512-"):
		return strings.TrimPrefix(expected, "sha512-") == actual512B64
	case strings.HasPrefix(expected, "sha256-"):
		raw, err := hex.DecodeString(actualHex)
		if err != nil {
			return false
		}
		return strings.TrimPrefix(expected, "sha256-") == base64.StdEncoding.EncodeToString(raw)
	case len(expected) == 64:
		return strings.EqualFold(expected, actualHex)
	}
	return false
}

func validSHA256(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(value); err != nil {
		return ""
	}
	return value
}

// classifyVerifyDuplicates 同模块同 identity（名称/版本/文件名）下按实际内容分组：
// 内容相同 → 多份副本，只留一份；内容不同 → 标记 content_conflict（不自动删）。
func classifyVerifyDuplicates(items []cacheVerifyItem, entries []cache.Entry, roots map[string]string) {
	byKey := make(map[string]cache.Entry, len(entries))
	byIdentity := map[string][]int{}
	for _, entry := range entries {
		byKey[entry.Key] = entry
	}
	for i := range items {
		if items[i].ActualSHA256 == "" || items[i].Status == "invalid" || items[i].Status == "missing" || items[i].Status == "cancelled" {
			continue
		}
		identity := verifyIdentity(items[i])
		if identity == "" {
			continue
		}
		byIdentity[identity] = append(byIdentity[identity], i)
	}
	for _, group := range byIdentity {
		byDigest := map[string][]int{}
		hasReferenceConflict := false
		for _, i := range group {
			byDigest[items[i].ActualSHA256] = append(byDigest[items[i].ActualSHA256], i)
			if items[i].Status == "reference_conflict" {
				hasReferenceConflict = true
			}
		}
		if len(byDigest) > 1 {
			for _, i := range group {
				items[i].ContentConflict = true
			}
		}
		if len(byDigest) > 1 || hasReferenceConflict {
			continue
		}
		for _, equal := range byDigest {
			if len(equal) < 2 {
				continue
			}
			sort.Slice(equal, func(a, b int) bool {
				x, y := items[equal[a]], items[equal[b]]
				if (x.Status == "valid") != (y.Status == "valid") {
					return x.Status == "valid"
				}
				root := roots[x.Platform]
				xCurrent := root != "" && strings.HasPrefix(x.SourceURL, root+"/")
				yCurrent := root != "" && strings.HasPrefix(y.SourceURL, root+"/")
				if xCurrent != yCurrent {
					return xCurrent
				}
				return byKey[x.Key].LastAccess.After(byKey[y.Key].LastAccess)
			})
			keeper := items[equal[0]]
			for _, i := range equal[1:] {
				items[i].Status = "duplicate"
				items[i].DuplicateOf = keeper.Key
				items[i].DuplicateName = keeper.Filename
				items[i].DuplicateSource = keeper.SourceURL
				items[i].RecommendedDelete = true
			}
		}
	}
}

func verifyIdentity(item cacheVerifyItem) string {
	name := strings.ToLower(strings.TrimSpace(item.Name))
	version := strings.ToLower(strings.TrimSpace(item.Version))
	filename := strings.ToLower(strings.TrimSpace(item.Filename))
	if name == "" && filename == "" {
		return ""
	}
	return item.Platform + "\x00" + name + "\x00" + version + "\x00" + filename
}

type deleteEntriesRequest struct {
	Keys      []string             `json:"keys"`
	CreatedAt map[string]time.Time `json:"created_at,omitempty"`
}

func (s *Server) deletePackageEntries(w http.ResponseWriter, r *http.Request) {
	var req deleteEntriesRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Keys) == 0 || len(req.Keys) > 500 {
		http.Error(w, "keys must contain 1 to 500 entries", http.StatusBadRequest)
		return
	}
	seen := map[string]struct{}{}
	deleted, missing := 0, 0
	removedKeys := make([]string, 0, len(req.Keys))
	for _, raw := range req.Keys {
		key := strings.TrimSpace(raw)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		removed, err := s.dropCacheEntry(key, req.CreatedAt[key])
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !removed {
			missing++
			continue
		}
		removedKeys = append(removedKeys, key)
		deleted++
	}
	s.pruneVerifyReport(removedKeys)
	writeJSON(w, http.StatusOK, map[string]int{"deleted": deleted, "missing": missing})
}

// pruneVerifyReport 把已删除的 cache key 从上次校验结果里摘掉，
// 这样前端删完只需刷新当前页，不必为了一个文件重跑整库哈希校验。
func (s *Server) pruneVerifyReport(keys []string) {
	if len(keys) == 0 {
		return
	}
	gone := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		gone[key] = struct{}{}
	}
	s.verifyMu.Lock()
	defer s.verifyMu.Unlock()
	items := s.verifyReport.Items
	if len(items) == 0 {
		return
	}
	kept := make([]cacheVerifyItem, 0, len(items))
	var recoverable int64
	issueTotal := 0
	for _, item := range items {
		if _, drop := gone[item.Key]; drop {
			continue
		}
		kept = append(kept, item)
		if item.Status != "valid" {
			issueTotal++
		}
		if item.RecommendedDelete && item.Status != "missing" {
			recoverable += item.Size
		}
	}
	s.verifyReport.Items = kept
	s.verifyReport.IssueTotal = issueTotal
	s.verifyReport.Recoverable = recoverable
}

// dropCacheEntry 删除单条缓存，并取消指向同一 URL 的在途下载 / 预取任务。
// createdAt 非零时做「创建时间未变才删除」的乐观校验，避免删掉刚被替换的新条目。
func (s *Server) dropCacheEntry(key string, createdAt time.Time) (bool, error) {
	entry, ok := s.cache.GetRaw(key)
	if !ok {
		return false, nil
	}
	if s.prefetch != nil {
		s.prefetch.Cancel(entry.SourceURL)
	}
	if s.dl != nil {
		s.dl.CancelInFlight(key)
	}
	if !createdAt.IsZero() {
		removed, err := s.cache.DeleteIfCreatedAt(key, createdAt)
		if err != nil {
			return false, err
		}
		return removed, nil
	}
	return true, s.cache.DeleteRequested(key)
}
