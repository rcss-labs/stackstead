package imageupdate

import (
	"context"
	"testing"
	"time"
)

func TestSchedulerNoBurstAfterRestart(t *testing.T) {
	start := t0
	cases := []struct {
		name    string
		lastRun time.Time
		want    time.Time
	}{
		{"never ran", time.Time{}, start.Add(2 * time.Minute)},
		{"overdue", start.Add(-48 * time.Hour), start.Add(2 * time.Minute)},
		{"ran recently", start.Add(-time.Hour), start.Add(5 * time.Hour)},
	}
	for _, c := range cases {
		if got := nextRun(start, c.lastRun, 6*time.Hour, 0.5); !got.Equal(c.want) {
			t.Errorf("%s: next = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSchedulerJitterBounds(t *testing.T) {
	last := t0
	for _, c := range []struct {
		random float64
		want   time.Duration
	}{{0, 9 * time.Hour}, {0.5, 10 * time.Hour}, {1, 11 * time.Hour}} {
		if got := nextRun(t0, last, 10*time.Hour, c.random).Sub(last); got != c.want {
			t.Errorf("random %v: wait = %v, want %v", c.random, got, c.want)
		}
	}
}

// After a check at a long interval, a shorter one must not wait for the old one
// to pass.
func TestShorterIntervalTakesEffectAfterACheck(t *testing.T) {
	e := newEnv(t)
	waits := make(chan time.Duration)
	fire := make(chan time.Time)
	cfg := e.svc.cfg
	cfg.Ops = nil
	cfg.After = func(d time.Duration) <-chan time.Time { waits <- d; return fire }
	svc := New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { svc.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	if got := <-waits; got != startDelay {
		t.Errorf("first wait = %v", got)
	}
	fire <- time.Time{}
	if got := <-waits; got < 5*time.Hour {
		t.Errorf("wait after a check = %v, want about the interval", got)
	}
	if err := svc.SetInterval(ctx, 3600); err != nil {
		t.Fatal(err)
	}
	if got := <-waits; got > 70*time.Minute {
		t.Errorf("wait after choosing 1h = %v", got)
	}
}
