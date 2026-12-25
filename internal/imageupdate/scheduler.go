package imageupdate

import (
	"context"
	"time"
)

const startDelay = 2 * time.Minute

// nextRun is when the next scheduled check is due: the interval ±10 % after the
// last one, and not before start+2 min, so a restart never causes a burst.
func nextRun(start, last time.Time, interval time.Duration, random float64) time.Time {
	earliest := start.Add(startDelay)
	if last.IsZero() {
		return earliest
	}
	jitter := time.Duration((random - 0.5) * 0.2 * float64(interval))
	if next := last.Add(interval + jitter); next.After(earliest) {
		return next
	}
	return earliest
}

// Run checks on the schedule until ctx is done, then stops running checks.
func (s *Service) Run(ctx context.Context) {
	defer s.Close()
	start := s.cfg.Now()
	for ctx.Err() == nil {
		interval, err := s.cfg.Store.Interval(ctx)
		if err != nil {
			s.cfg.Log.Warn("image check: read interval", "err", err)
		}
		last, err := s.cfg.Store.LastRun(ctx)
		if err != nil {
			s.cfg.Log.Warn("image check: read last run", "err", err)
		}
		var due <-chan time.Time
		var next time.Time
		if interval > 0 {
			next = nextRun(start, last, interval, random())
			due = s.cfg.After(next.Sub(s.cfg.Now()))
		}
		s.mu.Lock()
		s.nextRun = next
		s.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-s.kick:
			// The wait set below belongs to the old interval.
			if now := s.cfg.Now(); start.After(now) {
				start = now
			}
		case <-due:
			s.CheckNow("")
			s.checks.Wait()
			// A run that could not record itself must not repeat at once.
			start = s.cfg.Now().Add(interval - startDelay)
		}
	}
}

// Recover closes the runs a stopped server left open. Call it before serving.
func (s *Service) Recover(ctx context.Context) error {
	return s.cfg.Store.MarkInterrupted(ctx, s.cfg.Now())
}

// SetInterval stores the check interval in seconds (0 = off) and reschedules.
func (s *Service) SetInterval(ctx context.Context, seconds int) error {
	if !validInterval(seconds) {
		return &BadRequest{"intervalSeconds must be 0 or between 3600 and 604800"}
	}
	if err := s.cfg.Store.SetInterval(ctx, seconds); err != nil {
		return err
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
	return nil
}

// Schedule reports the interval in seconds and the last and next check; a zero
// time means none.
func (s *Service) Schedule(ctx context.Context) (interval int, last, next time.Time, err error) {
	d, err := s.cfg.Store.Interval(ctx)
	if err != nil {
		return 0, last, next, err
	}
	last, err = s.cfg.Store.LastRun(ctx)
	s.mu.Lock()
	next = s.nextRun
	s.mu.Unlock()
	return int(d / time.Second), last, next, err
}
