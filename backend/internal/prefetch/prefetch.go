package prefetch

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
	"github.com/nihaoyanzu/cistern/internal/platform"
	_ "github.com/nihaoyanzu/cistern/internal/platform/docker"
	_ "github.com/nihaoyanzu/cistern/internal/platform/goproxy"
	_ "github.com/nihaoyanzu/cistern/internal/platform/huggingface"
	_ "github.com/nihaoyanzu/cistern/internal/platform/maven"
	_ "github.com/nihaoyanzu/cistern/internal/platform/npm"
	_ "github.com/nihaoyanzu/cistern/internal/platform/pypi"
	"github.com/nihaoyanzu/cistern/internal/scheduler"
)

type manualItem struct {
	Spec     string
	Platform string // 提交时的模块；空则由展开认领者决定
}

type workToken struct {
	all           uint64
	platform      string
	platformEpoch uint64
}

type Service struct {
	cfg   *config.Manager
	cache *cache.Manager
	dl    *downloader.Engine
	sched *scheduler.Scheduler
	log   *zap.Logger

	mu               sync.Mutex
	drainMu          sync.Mutex
	manual           []manualItem
	cancel           map[string]context.CancelFunc
	active           map[string]waitingItem
	activeRun        map[string]uint64
	nextRunID        uint64
	transit          map[uint64]waitingItem
	nextTransitID    uint64
	allEpoch         uint64
	platformEpoch    map[string]uint64
	shuttingDown     bool
	lastPersist      time.Time
	persistScheduled bool
	root             context.Context
	delayed          []delayedItem
	waiting          []waitingItem // Host 文件槽满时排队，不耗 attempt
}

func New(cfg *config.Manager, c *cache.Manager, dl *downloader.Engine, sched *scheduler.Scheduler, log *zap.Logger) *Service {
	return &Service{
		cfg:           cfg,
		cache:         c,
		dl:            dl,
		sched:         sched,
		log:           log,
		cancel:        map[string]context.CancelFunc{},
		active:        map[string]waitingItem{},
		activeRun:     map[string]uint64{},
		transit:       map[uint64]waitingItem{},
		platformEpoch: map[string]uint64{},
		root:          context.Background(),
	}
}

// Work taken out of a queue must still be current when it starts or requeues.
func (s *Service) tokenLocked(rawURL, platformHint string) workToken {
	platformName := normalizePrefetchPlatform(platformHint)
	if platformName == "" {
		platformName = platformNameForItem(rawURL)
	}
	return workToken{all: s.allEpoch, platform: platformName, platformEpoch: s.platformEpoch[platformName]}
}

func (s *Service) tokenCurrentLocked(token workToken) bool {
	return token.all == s.allEpoch && token.platformEpoch == s.platformEpoch[token.platform]
}

func (s *Service) invalidateMatching(platform string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidateMatchingLocked(platform)
}

func (s *Service) invalidateMatchingLocked(platform string) {
	if platform == "" {
		s.allEpoch++
	} else {
		s.platformEpoch[platform]++
	}
}

func (s *Service) Start(ctx context.Context) {
	s.root = ctx
	s.restorePending()
	go s.loop(ctx)
	go s.drainManual(ctx)
	go s.drainDelayed(ctx)
	go s.drainWaiting(ctx)
}

// PrepareShutdown freezes the durable queue before cancellation unwinds workers.
func (s *Service) PrepareShutdown() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.persistPendingNowLocked(); err != nil {
		return err
	}
	s.shuttingDown = true
	return nil
}

func (s *Service) ResumeAfterFailedRestart() {
	s.mu.Lock()
	s.shuttingDown = false
	for id, item := range s.transit {
		s.waiting = append(s.waiting, item)
		delete(s.transit, id)
	}
	s.persistPendingNowLocked()
	s.mu.Unlock()
	go s.drainManual(s.root)
	go s.drainDelayed(s.root)
	go s.drainWaiting(s.root)
}

// EnqueuePlatform 接受包文件 URL 或各平台规格；platform 为提交页模块，下载任务沿用该平台。
func (s *Service) EnqueuePlatform(items []string, platform string) error {
	platform = normalizePrefetchPlatform(platform)
	s.mu.Lock()
	if s.shuttingDown {
		s.mu.Unlock()
		return fmt.Errorf("service is restarting")
	}
	previous := len(s.manual)
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		s.manual = append(s.manual, manualItem{Spec: it, Platform: platform})
	}
	if err := s.persistPendingNowLocked(); err != nil {
		s.manual = s.manual[:previous]
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	go s.drainManual(s.root)
	return nil
}

func (s *Service) loop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var manualTick int
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.drainDelayed(ctx)
			s.drainWaiting(ctx)
			manualTick++
			if manualTick%8 == 0 { // ~16s
				s.drainManual(ctx)
			}
		}
	}
}

func (s *Service) drainManual(ctx context.Context) {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()
	for {
		s.mu.Lock()
		if len(s.manual) == 0 || ctx.Err() != nil || s.shuttingDown {
			s.mu.Unlock()
			return
		}
		item := s.manual[0]
		token := s.tokenLocked(item.Spec, item.Platform)
		s.mu.Unlock()
		urls, ownerPlat, err := s.expandItem(ctx, item.Spec)
		plat := item.Platform
		if plat == "" {
			plat = ownerPlat
		}
		s.mu.Lock()
		current := s.tokenCurrentLocked(token) && !s.shuttingDown
		s.mu.Unlock()
		if !current || ctx.Err() != nil {
			continue
		}
		if err != nil {
			s.failResolve(item.Spec, plat, err)
		} else if len(urls) == 0 {
			s.failResolve(item.Spec, plat, fmt.Errorf("未找到匹配文件"))
		} else {
			s.log.Info("prefetch resolved",
				zap.String("item", item.Spec),
				zap.String("platform", plat),
				zap.Int("files", len(urls)),
			)
			for _, u := range urls {
				s.startOneAttempt(ctx, u, plat, 0, token)
			}
		}
		s.mu.Lock()
		if len(s.manual) > 0 && s.manual[0] == item {
			s.manual = s.manual[1:]
			s.savePendingLocked()
		}
		s.mu.Unlock()
	}
}

func (s *Service) failResolve(item, plat string, err error) {
	if plat == "" {
		plat = platformNameForItem(item)
	}
	taskID := s.sched.Begin(plat, item, scheduler.PriorityPrefetch, false, false)
	s.sched.MarkRunning(taskID)
	s.sched.End(taskID, err)
	s.log.Warn("prefetch resolve failed", zap.String("item", item), zap.String("platform", plat), zap.Error(err))
}

func platformNameForItem(item string) string {
	if p := platform.LookupPrefetchOwner(item); p != nil {
		return p.Name()
	}
	return "unknown"
}

// resolvePlatform 优先用提交/展开带来的平台提示；否则再按 URL 认领；不再默认落到 pypi。
func resolvePlatform(cfg config.Config, rawURL, hint string) (platform.Platform, config.PlatformConfig, string) {
	hint = normalizePrefetchPlatform(hint)
	if hint != "" {
		if p := platform.ByName(hint); p != nil {
			pcfg, ok := cfg.Platforms[hint]
			if !ok {
				pcfg = config.PlatformConfig{
					Download: config.DownloadConfig{Concurrency: 16, ChunkSize: 5 * 1024 * 1024, MinSize: 100 * 1024},
				}
			}
			return p, pcfg, hint
		}
	}
	if p := platform.LookupPrefetchOwner(rawURL); p != nil {
		name := p.Name()
		pcfg, ok := cfg.Platforms[name]
		if !ok {
			return p, config.PlatformConfig{
				Download: config.DownloadConfig{Concurrency: 16, ChunkSize: 5 * 1024 * 1024, MinSize: 100 * 1024},
			}, name
		}
		return p, pcfg, name
	}
	return nil, config.PlatformConfig{
		Download: config.DownloadConfig{Concurrency: 16, ChunkSize: 5 * 1024 * 1024, MinSize: 100 * 1024},
	}, "unknown"
}

func (s *Service) expandItem(ctx context.Context, item string) (urls []string, ownerPlat string, err error) {
	cfg := s.cfg.Get()
	env := platform.PrefetchExpandEnv{
		Ctx:     ctx,
		Cfg:     cfg,
		Backend: s,
		Log:     s.log,
	}
	for _, exp := range platform.PrefetchExpanders() {
		if !exp.OwnsPrefetchItem(item) {
			continue
		}
		// 最高优先级认领者已禁用：直接失败，禁止落到更低优先级平台继续展开
		if p, ok := exp.(platform.Platform); ok {
			name := p.Name()
			if pcfg, ok := cfg.Platforms[name]; ok && !pcfg.Enabled {
				return nil, name, fmt.Errorf("%s 模块未启用", name)
			}
			ownerPlat = name
		}
		urls, err = exp.ExpandPrefetchItem(env, item)
		return urls, ownerPlat, err
	}
	// 未被任何平台认领的绝对 URL：原样入队
	if strings.HasPrefix(item, "http://") || strings.HasPrefix(item, "https://") {
		return []string{item}, "", nil
	}
	return nil, "", fmt.Errorf("无法识别预取项: %s", item)
}

// PrefetchBackend
func (s *Service) ProxyBytes(ctx context.Context, method, rawURL string, headers http.Header, body io.Reader, plat string, prefetch bool) (int, http.Header, []byte, error) {
	return s.dl.ProxyBytes(ctx, method, rawURL, headers, body, plat, prefetch)
}

func (s *Service) PutBytes(key string, body []byte, contentType string, ttlSeconds int, meta cache.Meta) (*cache.Entry, error) {
	return s.cache.PutBytes(key, body, contentType, ttlSeconds, meta)
}

func (s *Service) FetchSimpleIndex(ctx context.Context, indexURL, plat string, ttlSeconds int, prefetch bool) ([]byte, string, error) {
	return s.dl.FetchSimpleIndex(ctx, indexURL, plat, ttlSeconds, prefetch)
}

func (s *Service) FetchMetadata(ctx context.Context, metaURL, plat string, ttlSeconds int, prefetch bool) ([]byte, error) {
	return s.dl.FetchMetadata(ctx, metaURL, plat, ttlSeconds, prefetch)
}

func (s *Service) RememberDigest(rawURL, sha256hex string) {
	downloader.RememberDigest(rawURL, sha256hex)
}

func (s *Service) Cancel(urlOrID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 含 P0 交互：调度器标 cancelled 并 abort 已 Bind 的请求 ctx
	taskURL, marked := s.sched.CancelTask(urlOrID)
	keys := []string{urlOrID}
	if taskURL != "" {
		keys = append(keys, taskURL)
	}
	if u, ok := s.sched.URLOf(urlOrID); ok && u != "" {
		keys = append(keys, u)
	}

	stopped := false
	seen := map[string]struct{}{}
	for _, k := range keys {
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		if c, ok := s.cancel[k]; ok {
			c()
			delete(s.cancel, k)
			delete(s.active, k)
			delete(s.activeRun, k)
			stopped = true
		}
	}
	if stopped {
		s.savePendingLocked()
	}
	return stopped || marked
}

// CancelMatching 取消本平台（空=全部）活跃预取 P1/P2，并打断下载 ctx、清空待展开 manual。
func (s *Service) CancelMatching(platform string) int {
	platform = normalizePrefetchPlatform(platform)
	n := s.sched.CancelMatching(scheduler.Match{Platform: platform, PrefetchOnly: true}, true)
	s.clearPrefetchMatching(platform)
	return n
}

// Purge 同一调度锁内取消预取（P1/P2）并清理终态任务，再打断下载 ctx / manual（不伤 P0）。
func (s *Service) Purge(platform string) (cancelled, cleared int) {
	platform = normalizePrefetchPlatform(platform)
	cancelled, cleared = s.sched.PurgePrefetch(platform)
	s.clearPrefetchMatching(platform)
	return cancelled, cleared
}

// PurgeAll 取消匹配平台全部活跃任务（含 P0）并清理终态任务，再打断预取下载 ctx / manual。
func (s *Service) PurgeAll(platform string) (cancelled, cleared int) {
	platform = normalizePrefetchPlatform(platform)
	cancelled, cleared = s.sched.PurgeAll(platform)
	s.clearPrefetchMatching(platform)
	return cancelled, cleared
}

func normalizePrefetchPlatform(platform string) string {
	platform = strings.ToLower(strings.TrimSpace(platform))
	switch platform {
	case "hf":
		return "huggingface"
	case "go":
		return "goproxy"
	default:
		return platform
	}
}

func (s *Service) clearPrefetchMatching(platform string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidateMatchingLocked(platform)
	cfg := s.cfg.Get()
	for rawURL, cancel := range s.cancel {
		if platform != "" {
			name := normalizePrefetchPlatform(s.active[rawURL].platform)
			if name == "" {
				_, _, name = resolvePlatform(cfg, rawURL, "")
			}
			if name != platform {
				continue
			}
		}
		cancel()
		delete(s.cancel, rawURL)
		delete(s.active, rawURL)
		delete(s.activeRun, rawURL)
	}
	for id, item := range s.transit {
		if platform == "" || s.tokenLocked(item.url, item.platform).platform == platform {
			delete(s.transit, id)
		}
	}
	if platform == "" {
		s.manual = nil
	} else {
		kept := s.manual[:0]
		for _, it := range s.manual {
			plat := it.Platform
			if plat == "" {
				plat = platformNameForItem(it.Spec)
			}
			if plat != platform {
				kept = append(kept, it)
			}
		}
		s.manual = kept
	}
	s.clearDelayedLocked(platform)
	s.clearWaitingLocked(platform)
	s.savePendingLocked()
}
