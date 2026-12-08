package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	pypihandler "github.com/nihaoyanzu/cistern/internal/handlers/pypi"
)

type pypiVerifyItem struct {
	Key               string    `json:"key"`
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

type pypiVerifyReport struct {
	State       string           `json:"state"` // idle | running | completed | cancelled
	StartedAt   time.Time        `json:"started_at,omitempty"`
	FinishedAt  time.Time        `json:"finished_at,omitempty"`
	Total       int              `json:"total"`
	Scanned     int              `json:"scanned"`
	IssueTotal  int              `json:"issue_total"`
	Page        int              `json:"page"`
	PageSize    int              `json:"page_size"`
	Recoverable int64            `json:"recoverable_bytes"`
	Items       []pypiVerifyItem `json:"items"`
}

func (s *Server) getPyPIVerify(w http.ResponseWriter, r *http.Request) {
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
	pageItems := make([]pypiVerifyItem, 0, pageSize)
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

// getPyPIVerifyKeys 返回所有问题条目（或仅建议删除的）key，供前端「全选所有问题」。
// 报告可能有上千条，逐页拉完整报告只为拼 key 太浪费；这里只回 key/大小/创建时间。
func (s *Server) getPyPIVerifyKeys(w http.ResponseWriter, r *http.Request) {
	suggested := r.URL.Query().Get("suggested") == "1"
	s.verifyMu.RLock()
	state := s.verifyReport.State
	items := make([]pypiVerifyItem, 0, s.verifyReport.IssueTotal)
	for _, item := range s.verifyReport.Items {
		if item.Status == "valid" {
			continue
		}
		if suggested && !item.RecommendedDelete {
			continue
		}
		items = append(items, pypiVerifyItem{
			Key:               item.Key,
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

func (s *Server) startPyPIVerify(w http.ResponseWriter, _ *http.Request) {
	s.verifyMu.Lock()
	if s.verifyReport.State == "running" {
		s.verifyMu.Unlock()
		http.Error(w, "PyPI verification already running", http.StatusConflict)
		return
	}
	entries := make([]cache.Entry, 0)
	for _, entry := range s.cache.List() {
		if entry.Kind == "package" && cache.ClassifyPlatform(entry) == "pypi" {
			entries = append(entries, entry)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.verifyCancel = cancel
	s.verifyReport = pypiVerifyReport{State: "running", StartedAt: time.Now(), Total: len(entries), Items: []pypiVerifyItem{}}
	s.verifyMu.Unlock()
	currentRoot := strings.TrimRight(s.cfg.Get().Platforms["pypi"].FileUpstream, "/")
	go s.runPyPIVerify(ctx, entries, currentRoot)
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "total": len(entries)})
}

func (s *Server) cancelPyPIVerify(w http.ResponseWriter, _ *http.Request) {
	s.verifyMu.RLock()
	cancel := s.verifyCancel
	running := s.verifyReport.State == "running"
	s.verifyMu.RUnlock()
	if running && cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": running})
}

func (s *Server) runPyPIVerify(ctx context.Context, entries []cache.Entry, currentRoot string) {
	items := make([]pypiVerifyItem, 0, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		item := s.verifyPyPIEntry(ctx, entry)
		items = append(items, item)
		s.verifyMu.Lock()
		s.verifyReport.Scanned = len(items)
		s.verifyMu.Unlock()
	}
	classifyPyPIDuplicates(items, entries, currentRoot)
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

func (s *Server) verifyPyPIEntry(ctx context.Context, entry cache.Entry) pypiVerifyItem {
	info := pypihandler.ParseArtifactURL(entry.SourceURL, entry.Kind)
	item := pypiVerifyItem{Key: entry.Key, CreatedAt: entry.CreatedAt, Filename: info.Filename, SourceURL: entry.SourceURL, Size: entry.Size}
	if item.Filename == "" {
		item.Filename = entry.SourceURL
	}
	indexDigest := validSHA256(downloader.LookupDigest(entry.SourceURL))
	storedDigest := validSHA256(entry.Digest)
	item.ExpectedSHA256 = indexDigest
	if item.ExpectedSHA256 == "" {
		item.ExpectedSHA256 = storedDigest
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
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			item.Status = "cancelled"
			return item
		}
		n, err := file.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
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
	item.ActualSHA256 = hex.EncodeToString(h.Sum(nil))
	switch {
	case indexDigest != "" && storedDigest != "" && indexDigest != storedDigest:
		item.Status = "reference_conflict"
	case item.ExpectedSHA256 == "":
		item.Status = "unverified"
	case item.ActualSHA256 != item.ExpectedSHA256:
		item.Status = "invalid"
		item.RecommendedDelete = true
	default:
		item.Status = "valid"
	}
	return item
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

func classifyPyPIDuplicates(items []pypiVerifyItem, entries []cache.Entry, currentRoot string) {
	byKey := make(map[string]cache.Entry, len(entries))
	byArtifact := map[string][]int{}
	for _, entry := range entries {
		byKey[entry.Key] = entry
	}
	for i := range items {
		if items[i].ActualSHA256 == "" || items[i].Status == "invalid" || items[i].Status == "missing" || items[i].Status == "cancelled" {
			continue
		}
		info := pypihandler.ParseArtifactURL(items[i].SourceURL, "package")
		if info.Name == "" || info.Filename == "" {
			continue
		}
		identity := strings.ToLower(info.Name + "/" + info.Version + "/" + info.Filename)
		byArtifact[identity] = append(byArtifact[identity], i)
	}
	for _, group := range byArtifact {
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
				xCurrent := strings.HasPrefix(x.SourceURL, currentRoot+"/")
				yCurrent := strings.HasPrefix(y.SourceURL, currentRoot+"/")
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
	kept := make([]pypiVerifyItem, 0, len(items))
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
