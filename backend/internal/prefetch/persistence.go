package prefetch

import (
	"context"
	"time"

	"go.uber.org/zap"
)

const pendingStateKey = "prefetch_pending_v1"

type pendingURL struct {
	URL      string    `json:"url"`
	Platform string    `json:"platform"`
	Attempt  int       `json:"attempt"`
	After    time.Time `json:"after,omitempty"`
}

type pendingState struct {
	Manual  []manualItem `json:"manual"`
	Delayed []pendingURL `json:"delayed"`
	Waiting []pendingURL `json:"waiting"`
	Transit []pendingURL `json:"transit,omitempty"`
	Active  []pendingURL `json:"active"`
}

// Call with s.mu held. A failed save leaves the in-memory queue intact.
func (s *Service) savePendingLocked() {
	if s.shuttingDown {
		return
	}
	if wait := time.Second - time.Since(s.lastPersist); wait > 0 {
		if !s.persistScheduled {
			s.persistScheduled = true
			time.AfterFunc(wait, func() {
				s.mu.Lock()
				s.persistScheduled = false
				s.savePendingLocked()
				s.mu.Unlock()
			})
		}
		return
	}
	s.persistPendingNowLocked()
}

func (s *Service) persistPendingNowLocked() error {
	if s.shuttingDown {
		return nil
	}
	s.lastPersist = time.Now()
	state := pendingState{Manual: append([]manualItem(nil), s.manual...)}
	for _, item := range s.delayed {
		state.Delayed = append(state.Delayed, pendingURL{item.url, item.platform, item.attempt, item.after})
	}
	for _, item := range s.waiting {
		state.Waiting = append(state.Waiting, pendingURL{URL: item.url, Platform: item.platform, Attempt: item.attempt})
	}
	for _, item := range s.transit {
		state.Transit = append(state.Transit, pendingURL{URL: item.url, Platform: item.platform, Attempt: item.attempt})
	}
	for _, item := range s.active {
		state.Active = append(state.Active, pendingURL{URL: item.url, Platform: item.platform, Attempt: item.attempt})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.cfg.Store().PutJSON(ctx, pendingStateKey, state); err != nil {
		if s.log != nil {
			s.log.Warn("save pending prefetch", zap.Error(err))
		}
		return err
	}
	return nil
}

func (s *Service) restorePending() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var state pendingState
	ok, err := s.cfg.Store().GetJSON(ctx, pendingStateKey, &state)
	if err != nil || !ok {
		if err != nil && s.log != nil {
			s.log.Warn("restore pending prefetch", zap.Error(err))
		}
		return
	}
	s.mu.Lock()
	s.manual = append(state.Manual, s.manual...)
	for _, item := range state.Delayed {
		s.delayed = append(s.delayed, delayedItem{url: item.URL, platform: item.Platform, attempt: item.Attempt, after: item.After})
	}
	for _, item := range append(append(state.Waiting, state.Transit...), state.Active...) {
		s.waiting = append(s.waiting, waitingItem{url: item.URL, platform: item.Platform, attempt: item.Attempt})
	}
	s.savePendingLocked()
	s.mu.Unlock()
}
