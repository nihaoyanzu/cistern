package prefetch

import (
	"context"
	"time"
)

type delayedItem struct {
	url      string
	platform string
	attempt  int
	after    time.Time
}

// waitingItem 因 Host 文件槽满而排队；不消耗 delayedBackoff attempt。
type waitingItem struct {
	url      string
	platform string
	attempt  int
}

var delayedBackoff = []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second, 90 * time.Second, 180 * time.Second}

func (s *Service) enqueueDelayed(rawURL, platform string, attempt int, token workToken) {
	if attempt >= len(delayedBackoff) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.tokenCurrentLocked(token) || s.shuttingDown {
		return
	}
	// 延迟重试优先：从等待队列剔除同 URL
	keptW := s.waiting[:0]
	for _, w := range s.waiting {
		if w.url != rawURL {
			keptW = append(keptW, w)
		}
	}
	s.waiting = keptW
	for _, d := range s.delayed {
		if d.url == rawURL {
			return
		}
	}
	s.delayed = append(s.delayed, delayedItem{
		url:      rawURL,
		platform: platform,
		attempt:  attempt,
		after:    time.Now().Add(delayedBackoff[attempt]),
	})
	s.savePendingLocked()
}

func (s *Service) enqueueWaiting(rawURL, platform string, attempt int, token workToken) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.tokenCurrentLocked(token) || s.shuttingDown {
		return
	}
	for _, d := range s.delayed {
		if d.url == rawURL {
			return
		}
	}
	for _, w := range s.waiting {
		if w.url == rawURL {
			return
		}
	}
	s.waiting = append(s.waiting, waitingItem{
		url:      rawURL,
		platform: platform,
		attempt:  attempt,
	})
	s.savePendingLocked()
}

func (s *Service) drainDelayed(ctx context.Context) {
	now := time.Now()
	s.mu.Lock()
	if s.shuttingDown {
		s.mu.Unlock()
		return
	}
	type readyItem struct {
		item      delayedItem
		token     workToken
		transitID uint64
	}
	var ready []readyItem
	kept := s.delayed[:0]
	for _, d := range s.delayed {
		if !d.after.After(now) {
			s.nextTransitID++
			id := s.nextTransitID
			if s.transit == nil {
				s.transit = map[uint64]waitingItem{}
			}
			s.transit[id] = waitingItem{url: d.url, platform: d.platform, attempt: d.attempt}
			ready = append(ready, readyItem{d, s.tokenLocked(d.url, d.platform), id})
		} else {
			kept = append(kept, d)
		}
	}
	s.delayed = kept
	s.mu.Unlock()
	for _, d := range ready {
		s.startOneAttempt(ctx, d.item.url, d.item.platform, d.item.attempt, d.token)
		s.finishTransit(d.transitID)
	}
}

func (s *Service) drainWaiting(ctx context.Context) {
	s.mu.Lock()
	if s.shuttingDown {
		s.mu.Unlock()
		return
	}
	type readyItem struct {
		item      waitingItem
		token     workToken
		transitID uint64
	}
	items := make([]readyItem, 0, len(s.waiting))
	for _, item := range s.waiting {
		s.nextTransitID++
		id := s.nextTransitID
		if s.transit == nil {
			s.transit = map[uint64]waitingItem{}
		}
		s.transit[id] = item
		items = append(items, readyItem{item, s.tokenLocked(item.url, item.platform), id})
	}
	s.waiting = nil
	s.mu.Unlock()
	for _, w := range items {
		s.startOneAttempt(ctx, w.item.url, w.item.platform, w.item.attempt, w.token)
		s.finishTransit(w.transitID)
	}
}

func (s *Service) finishTransit(id uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shuttingDown {
		return
	}
	if _, ok := s.transit[id]; ok {
		delete(s.transit, id)
		s.savePendingLocked()
	}
}

// ClearDeferredMatching 清理延迟重试与文件槽等待队列（空 platform=全部）。
func (s *Service) ClearDeferredMatching(platform string) {
	platform = normalizePrefetchPlatform(platform)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidateMatchingLocked(platform)
	s.clearDelayedLocked(platform)
	s.clearWaitingLocked(platform)
	for id, item := range s.transit {
		if platform == "" || s.tokenLocked(item.url, item.platform).platform == platform {
			delete(s.transit, id)
		}
	}
	s.savePendingLocked()
}

func (s *Service) clearDelayedLocked(platform string) {
	if platform == "" {
		s.delayed = nil
		return
	}
	kept := s.delayed[:0]
	for _, d := range s.delayed {
		name := d.platform
		if name == "" {
			_, _, name = resolvePlatform(s.cfg.Get(), d.url, "")
		}
		if name != platform {
			kept = append(kept, d)
		}
	}
	s.delayed = kept
}

func (s *Service) clearWaitingLocked(platform string) {
	if platform == "" {
		s.waiting = nil
		return
	}
	kept := s.waiting[:0]
	for _, w := range s.waiting {
		name := w.platform
		if name == "" {
			_, _, name = resolvePlatform(s.cfg.Get(), w.url, "")
		}
		if name != platform {
			kept = append(kept, w)
		}
	}
	s.waiting = kept
}
