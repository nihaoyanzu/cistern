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
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/downloader"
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
		Key:        entry.Key,
		Platform:   platform,
		Name:       name,
		Version:    version,
		CreatedAt:  entry.CreatedAt,
		Filename:   filename,
		SourceURL:  entry.SourceURL,
		Size:       entry.Size,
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
	w := io.MultiWriter(h256, h512, h1)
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

	// 不同算法的摘要不能直接比大小；只在两边同算法且值不同时判 reference_conflict
	if digestConflict(indexDigest, storedDigest) {
		item.Status = "reference_conflict"
		return item
	}
	switch {
	case item.ExpectedSHA256 == "":
		item.Status = "unverified"
	case digestMatches(item.ExpectedSHA256, item.ActualSHA256, actual512, actualSHA1):
		item.Status = "valid"
	default:
		item.Status = "invalid"
		item.RecommendedDelete = true
	}
	return item
}

// normalizeDigest 保留裸 sha256 hex 与 SRI（sha256-/sha512-）；其它形式视为无摘要。
func normalizeDigest(value string) string {
	value = strings.TrimSpace(value)
	if len(value) == 64 {
		if _, err := hex.DecodeString(value); err == nil {
			return strings.ToLower(value)
		}
		return ""
	}
	if strings.HasPrefix(value, "sha256-") || strings.HasPrefix(value, "sha512-") || strings.HasPrefix(value, "sha1:") {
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

func digestMatches(expected, actualHex, actual512B64, actualSHA1 string) bool {
	switch {
	case strings.HasPrefix(expected, "sha1:"):
		return strings.TrimPrefix(expected, "sha1:") == actualSHA1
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
			keeper := items[equal[0]].Key
			for _, i := range equal[1:] {
				items[i].Status = "duplicate"
				items[i].DuplicateOf = keeper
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
