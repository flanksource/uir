package catalog

import (
	"context"
	"time"
)

// Prewarm runs one sweep at a time with a delay after each completed sweep.
func Prewarm(ctx context.Context, interval time.Duration, sweep func(context.Context)) {
	for ctx.Err() == nil {
		sweep(ctx)
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// PrewarmSweep deduplicates successful work within a single serial sweep.
// A fresh sweep observes changes to both source revisions and the cache.
type PrewarmSweep[K comparable] struct{ ready map[K]struct{} }

func (s *PrewarmSweep[K]) Warm(ctx context.Context, timeout time.Duration, key K, index func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := s.ready[key]; ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := index(ctx); err != nil {
		return err
	}
	if s.ready == nil {
		s.ready = make(map[K]struct{})
	}
	s.ready[key] = struct{}{}
	return nil
}
