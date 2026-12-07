package api

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	pypihandler "github.com/nihaoyanzu/cistern/internal/handlers/pypi"
	"github.com/nihaoyanzu/cistern/internal/platform"
)

// 包名列表独立于索引 HTML 缓存：落盘后重启可直接用，到期再后台刷新
const (
	catalogTTL          = 6 * time.Hour
	catalogCheckEvery   = 5 * time.Minute
	catalogPublishChunk = 5000
	catalogFileName     = "pypi-names.txt"
	catalogFileMagic    = "# cistern-catalog-v1"
	catalogFileMagicOld = "# mirrorhub-catalog-v1"
)

func (s *Server) catalogDir() string {
	return filepath.Join(s.cfg.Get().Cache.Dir, "catalog")
}

func (s *Server) catalogPath() string {
	return filepath.Join(s.catalogDir(), catalogFileName)
}

// pypiSimpleRoot 由上游地址推导 simple 根索引。
// 上游可能配成站点根（https://pypi.org），也可能已带 /simple（pip 用法），
// 后者再拼 /simple 会得到 https://pypi.org/simple/simple/ ——那是名为 simple 的包的索引，恒为空。
func pypiSimpleRoot(upstream string) string {
	up := strings.TrimRight(strings.TrimSpace(upstream), "/")
	if up == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(up), "/simple") {
		return up + "/"
	}
	return up + "/simple/"
}

func (s *Server) catalogRootURL() string {
	return pypiSimpleRoot(s.cfg.Get().Platforms["pypi"].Upstream)
}

// StartCatalog 启动时加载落盘索引，并定时/按需后台刷新
func (s *Server) StartCatalog(ctx context.Context) {
	root := s.catalogRootURL()
	if n, at, url, err := s.loadCatalogFile(); err == nil && len(n) > 0 {
		if url == "" || url == root {
			s.setCatalog(n, root, at, false, "")
			s.log.Info("loaded package catalog from disk",
				zap.Int("names", len(n)),
				zap.Time("updated_at", at),
			)
		} else {
			s.log.Info("disk catalog upstream mismatch, will refresh",
				zap.String("disk", url),
				zap.String("current", root),
			)
		}
	}
	s.kickCatalogRefresh(false)

	go func() {
		t := time.NewTicker(catalogCheckEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.kickCatalogRefresh(false)
			}
		}
	}()
}

func (s *Server) catalogInfo() (size int, ready bool, refreshing bool, updatedAt time.Time, lastErr string) {
	s.catalogMu.RLock()
	defer s.catalogMu.RUnlock()
	return len(s.catalogNames), len(s.catalogNames) > 0, s.catalogRefreshing, s.catalogAt, s.catalogLastErr
}

func (s *Server) catalogMetaJSON() map[string]any {
	size, ready, refreshing, at, lastErr := s.catalogInfo()
	out := map[string]any{
		"catalog_size":       size,
		"catalog_ready":      ready,
		"catalog_refreshing": refreshing,
		"catalog_error":      lastErr,
	}
	if refreshing {
		// 首次拉取可能持续数分钟，给出真实进度而不是无限「拉取中」
		out["catalog_pull_done"] = s.catalogPulled.Load()
		out["catalog_pull_total"] = s.catalogTotal.Load()
	}
	if !at.IsZero() {
		out["catalog_updated_at"] = at.Format(time.RFC3339)
	}
	return out
}

func (s *Server) setCatalog(names []string, url string, at time.Time, refreshing bool, lastErr string) {
	set := make(map[string]struct{}, len(names))
	for _, n := range names {
		set[n] = struct{}{}
	}
	s.catalogMu.Lock()
	s.catalogNames = names
	s.catalogNameSet = set
	s.catalogURL = url
	s.catalogAt = at
	s.catalogRefreshing = refreshing
	if lastErr != "" || !refreshing {
		s.catalogLastErr = lastErr
	}
	s.catalogMu.Unlock()
	s.clearSearchCache()
}

func (s *Server) publishCatalogChunk(names []string, url string, refreshing bool) {
	cp := make([]string, len(names))
	copy(cp, names)
	set := make(map[string]struct{}, len(cp))
	for _, n := range cp {
		set[n] = struct{}{}
	}
	s.catalogMu.Lock()
	s.catalogNames = cp
	s.catalogNameSet = set
	s.catalogURL = url
	s.catalogRefreshing = refreshing
	s.catalogMu.Unlock()
	s.clearSearchCache()
}

func (s *Server) clearSearchCache() {
	s.searchCacheMu.Lock()
	s.searchCache = map[string]searchCacheEntry{}
	s.searchCacheMu.Unlock()
}

func (s *Server) catalogNeedsRefresh() bool {
	root := s.catalogRootURL()
	s.catalogMu.RLock()
	defer s.catalogMu.RUnlock()
	if s.catalogRefreshing {
		return false
	}
	if len(s.catalogNames) == 0 {
		return true
	}
	if s.catalogURL != "" && s.catalogURL != root {
		return true
	}
	if s.catalogAt.IsZero() {
		return true
	}
	return time.Since(s.catalogAt) >= catalogTTL
}

// kickCatalogRefresh 非阻塞触发后台刷新；force 时即使未到期也刷新
func (s *Server) kickCatalogRefresh(force bool) {
	if !force && !s.catalogNeedsRefresh() {
		return
	}
	s.catalogMu.Lock()
	if s.catalogRefreshing {
		s.catalogMu.Unlock()
		return
	}
	s.catalogRefreshing = true
	s.catalogMu.Unlock()

	go s.refreshCatalog()
}

// triggerCatalogRefreshIfStale 搜索无结果时触发：若距上次刷新超过 minStale 则异步刷新
func (s *Server) triggerCatalogRefreshIfStale(minStale time.Duration) {
	s.catalogMu.RLock()
	refreshing := s.catalogRefreshing
	stale := s.catalogAt.IsZero() || time.Since(s.catalogAt) >= minStale
	s.catalogMu.RUnlock()
	if refreshing || !stale {
		return
	}
	s.kickCatalogRefresh(true)
}

func (s *Server) refreshCatalog() {
	defer func() {
		s.catalogMu.Lock()
		s.catalogRefreshing = false
		s.catalogMu.Unlock()
	}()

	if s.dl == nil {
		s.catalogMu.Lock()
		s.catalogLastErr = errNoDownloader.Error()
		s.catalogMu.Unlock()
		return
	}

	root := s.catalogRootURL()
	s.log.Info("refreshing package catalog", zap.String("url", root))

	// 根索引体积很大（数十 MB），慢链路下 10 分钟容易被截断
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	// 进度供管理台展示：已收压缩字节 / 压缩总长
	s.catalogPulled.Store(0)
	s.catalogTotal.Store(0)
	defer func() {
		s.catalogPulled.Store(0)
		s.catalogTotal.Store(0)
	}()

	// TTL=0：不把巨型根索引塞进通用包缓存；包名列表自有落盘文件
	body, err := s.dl.FetchBigIndex(ctx, root, func(done, total int64) {
		s.catalogPulled.Store(done)
		s.catalogTotal.Store(total)
	})
	if err != nil {
		s.log.Warn("package catalog refresh failed", zap.Error(err))
		s.catalogMu.Lock()
		s.catalogLastErr = err.Error()
		s.catalogMu.Unlock()
		return
	}
	if raw, gzErr := platform.MaybeGunzip(body); gzErr == nil {
		body = raw
	}

	names := pypihandler.ExtractPackageNames(body)
	if len(names) == 0 {
		// 兜底：上游返回 JSON（PEP 691）或我们自己解压后仍是压缩流时，换用通用抓取路径再试一次
		if alt, _, altErr := s.dl.FetchSimpleIndex(ctx, root, "pypi", 0, true); altErr == nil && len(alt) > 0 {
			names = pypihandler.ExtractPackageNames(alt)
		}
	}
	sort.Strings(names)
	at := time.Now()

	if len(names) == 0 {
		// 上游返回错误页/空索引时保留已有目录：否则一次抖动就会清空检索库
		s.catalogMu.Lock()
		s.catalogLastErr = "upstream returned no package names"
		s.catalogMu.Unlock()
		s.log.Warn("package catalog refresh returned no names", zap.String("url", root))
		return
	}

	s.catalogMu.RLock()
	progressive := len(s.catalogNames) == 0
	s.catalogMu.RUnlock()

	// 仅首次（内存尚无数据）分块发布，避免刷新时短暂缩表
	if progressive {
		for i := 0; i < len(names); i += catalogPublishChunk {
			end := i + catalogPublishChunk
			if end > len(names) {
				end = len(names)
			}
			s.publishCatalogChunk(names[:end], root, true)
			if end < len(names) {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}

	if err := s.saveCatalogFile(names, root, at); err != nil {
		s.log.Warn("save package catalog failed", zap.Error(err))
		s.setCatalog(names, root, at, false, err.Error())
		return
	}
	s.setCatalog(names, root, at, false, "")
	s.log.Info("package catalog refreshed",
		zap.Int("names", len(names)),
		zap.String("path", s.catalogPath()),
	)
}

func (s *Server) loadCatalogFile() (names []string, at time.Time, url string, err error) {
	f, err := os.Open(s.catalogPath())
	if err != nil {
		return nil, time.Time{}, "", err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	buf := make([]byte, 0, 64*1024)
	sc.Buffer(buf, 1024*1024)

	if !sc.Scan() {
		return nil, time.Time{}, "", fmt.Errorf("invalid catalog magic")
	}
	magic := strings.TrimSpace(sc.Text())
	if magic != catalogFileMagic && magic != catalogFileMagicOld {
		return nil, time.Time{}, "", fmt.Errorf("invalid catalog magic")
	}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if line == "---" {
			break
		}
		if strings.HasPrefix(line, "url=") {
			url = strings.TrimPrefix(line, "url=")
			continue
		}
		if strings.HasPrefix(line, "updated_at=") {
			at, _ = time.Parse(time.RFC3339, strings.TrimPrefix(line, "updated_at="))
			continue
		}
	}
	names = make([]string, 0, 65536)
	for sc.Scan() {
		name := strings.TrimSpace(sc.Text())
		if name == "" || strings.HasPrefix(name, "#") {
			continue
		}
		names = append(names, name)
	}
	if err := sc.Err(); err != nil {
		return nil, time.Time{}, "", err
	}
	if len(names) == 0 {
		return nil, time.Time{}, "", fmt.Errorf("empty catalog file")
	}
	return names, at, url, nil
}

func (s *Server) saveCatalogFile(names []string, url string, at time.Time) error {
	if err := os.MkdirAll(s.catalogDir(), 0o755); err != nil {
		return err
	}
	path := s.catalogPath()
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 256*1024)
	_, _ = fmt.Fprintf(bw, "%s\nurl=%s\nupdated_at=%s\n---\n", catalogFileMagic, url, at.UTC().Format(time.RFC3339))
	for _, name := range names {
		_, _ = bw.WriteString(name)
		_ = bw.WriteByte('\n')
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// ensureCatalogLoaded 只做落盘加载与触发后台刷新，绝不在请求路径拉全量索引
func (s *Server) ensureCatalogLoaded() {
	s.catalogMu.RLock()
	ready := len(s.catalogNames) > 0
	s.catalogMu.RUnlock()
	if !ready {
		if n, at, url, err := s.loadCatalogFile(); err == nil && len(n) > 0 {
			root := s.catalogRootURL()
			if url == "" || url == root {
				s.setCatalog(n, root, at, false, "")
			}
		}
	}
	s.kickCatalogRefresh(false)
}
