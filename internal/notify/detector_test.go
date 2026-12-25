package notify

import (
	"context"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/alerts"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

func TestDetectorOneNotificationPerIncident(t *testing.T) {
	r := newRig(t)
	r.alerts.set(unhealthyApp)
	want(t, r.tick(0))
	want(t, r.tick(2*time.Minute), "1 open unhealthy media/app")
	want(t, r.tick(time.Hour))
	r.alerts.set()
	want(t, r.tick(time.Minute))
	want(t, r.tick(2*time.Minute), "1 recovered unhealthy media/app")
	want(t, r.tick(time.Hour))
}

func TestOnlyNotifiableEnabledKindsAreSent(t *testing.T) {
	r := newRig(t)
	r.alerts.set(alert("exited", "media", "a"), alert("port_clash", "media", "b"), alert("override", "media", ""),
		alert("parse_error", "media", ""), alert("metrics_degraded", "", ""), alert("notify_failing", "", ""))
	want(t, r.tick(0))
	want(t, r.tick(time.Hour))
}

// openRig returns a store holding one announced incident.
func openRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.alerts.set(unhealthyApp)
	r.tick(0)
	want(t, r.tick(2*time.Minute), "1 open unhealthy media/app")
	return r
}

func restarted(t *testing.T, old *rig) *rig {
	t.Helper()
	old.s.disp.stopAll()
	r := newRigAt(t, old.store)
	r.clock.now = old.clock.Now().Add(time.Hour)
	r.start()
	return r
}

func TestDetectorStartupNoResend(t *testing.T) {
	r := restarted(t, openRig(t))
	r.alerts.set(unhealthyApp)
	want(t, r.tick(0))
	want(t, r.tick(time.Hour))
}

func TestDetectorStartupRecoversClearedWhileDown(t *testing.T) {
	r := restarted(t, openRig(t))
	want(t, r.tick(0))
	want(t, r.tick(2*time.Minute), "1 recovered unhealthy media/app")
}

func TestDetectorResendsUnnotifiedOpen(t *testing.T) {
	r := newRig(t)
	r.box.setFail(1, &DeliveryError{Permanent: true, Msg: "rejected"})
	r.alerts.set(unhealthyApp)
	r.tick(0)
	want(t, r.tick(2*time.Minute))
	r.box.setFail(1, nil)
	want(t, r.tick(time.Minute)) // not at once
	r2 := restarted(t, r)
	r2.alerts.set(unhealthyApp)
	want(t, r2.tick(0), "1 open unhealthy media/app")
	want(t, r2.tick(time.Hour))
}

// Offline all night: the open never got out, so it is tried again later, once,
// and a problem that already ended sends nothing at all.
func TestUnnotifiedOpenIsRetriedWithoutAFlood(t *testing.T) {
	r := newRig(t)
	r.box.setFail(1, &DeliveryError{Permanent: true, Msg: "offline"})
	r.alerts.set(unhealthyApp, alert("unhealthy", "media", "db"))
	r.tick(0)
	r.tick(2 * time.Minute)
	r.alerts.set(unhealthyApp) // db recovered unannounced
	r.tick(time.Minute)
	r.tick(2 * time.Minute)
	r.box.setFail(1, nil)
	want(t, r.tick(20*time.Minute), "1 open unhealthy media/app")
	want(t, r.tick(20*time.Minute))
}

func TestDetectorFreezesContainerIncidentsWhileDisconnected(t *testing.T) {
	r := openRig(t)
	r.mu.Lock()
	r.connected = false
	r.mu.Unlock()
	r.alerts.set(alert("docker_disconnected", "", ""))
	want(t, r.tick(time.Minute))
	want(t, r.tick(10*time.Minute), "1 open docker_disconnected ")
	r.mu.Lock()
	r.connected = true
	r.mu.Unlock()
	r.alerts.set(unhealthyApp)
	want(t, r.tick(time.Minute))
	want(t, r.tick(5*time.Minute), "1 recovered docker_disconnected ")
}

func TestDetectorWaitsForFirstRestartScan(t *testing.T) {
	r := newRig(t)
	r.alerts.set(alert("restart_loop", "media", "app"))
	want(t, r.tick(0), "1 open restart_loop media/app")
	r2 := restarted(t, r)
	r2.restarts = nil
	want(t, r2.tick(0))
	want(t, r2.tick(time.Hour))
	r2.mu.Lock()
	r2.restarts = map[string]int{}
	r2.mu.Unlock()
	want(t, r2.tick(0))
	want(t, r2.tick(2*time.Minute), "1 recovered restart_loop media/app")
}

func TestDiskLowIsNotRecoveredWhileDockerIsGone(t *testing.T) {
	r := newRig(t)
	r.alerts.set(alert("disk_low", "", ""))
	want(t, r.tick(0), "1 open disk_low ")
	r.mu.Lock()
	r.connected = false
	r.mu.Unlock()
	r.alerts.set()
	want(t, r.tick(time.Minute))
	want(t, r.tick(time.Hour))
	r2 := restarted(t, r)
	r2.eventually("disk state restored", func() bool { r2.alerts.mu.Lock(); defer r2.alerts.mu.Unlock(); return len(r2.alerts.assumed) == 1 })
}

func TestDetectorWriteFailureSendsNothing(t *testing.T) {
	r := newRig(t)
	exec := func(q string) {
		if _, err := r.store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER no_insert BEFORE INSERT ON notify_incidents BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	r.alerts.set(alert("disk_low", "", ""))
	want(t, r.tick(0))
	want(t, r.tick(time.Minute))
	exec(`DROP TRIGGER no_insert`)
	want(t, r.tick(time.Minute), "1 open disk_low ")
}

func TestMutingARuleClosesSilently(t *testing.T) {
	r := openRig(t)
	err := r.s.SetRule(context.Background(), Scope{LevelService, "media", "app"}, KindUnhealthy, RuleFields{Enabled: ptr(false)})
	if err != nil {
		t.Fatal(err)
	}
	want(t, r.tick(time.Minute))
	want(t, r.tick(time.Hour))
}

// Stopping or removing a stack on purpose says nothing, even for a problem
// that had been announced.
func TestDeliberateStopSendsNothing(t *testing.T) {
	for _, action := range []string{"stop", "down"} {
		r := openRig(t)
		r.s.handleOperation(context.Background(), stacks.Operation{Stack: "media", Action: action, State: stacks.OpSucceeded})
		r.alerts.set(alert("exited", "media", "app"))
		want(t, r.tick(time.Minute))
		want(t, r.tick(time.Hour))
	}
}

func TestStackRemovalDropsRulesAndIncidents(t *testing.T) {
	r := openRig(t)
	if err := r.s.RemoveStack(context.Background(), "media"); err != nil {
		t.Fatal(err)
	}
	r.alerts.set()
	want(t, r.tick(time.Minute))
	want(t, r.tick(time.Hour))
}

func TestMinSeverityAndRecoveryGoesWhereTheOpenWent(t *testing.T) {
	r := newRigAt(t, newTestStore(t))
	r.addChannel("all", "info")
	id := r.addChannel("loud", "danger")
	r.start()
	r.alerts.set(alert("restart_loop", "media", "app"), alert("disk_low", "", ""))
	want(t, r.tick(0), "1 open restart_loop media/app", "1 open disk_low ", "2 open disk_low ")
	c, _ := r.store.Channel(context.Background(), id)
	c.MinSeverity = "info"
	if err := r.store.UpdateChannel(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	r.alerts.set()
	r.tick(time.Minute)
	got := r.tick(2 * time.Minute)
	want(t, got, "1 recovered restart_loop media/app", "1 recovered disk_low ", "2 recovered disk_low ")
}

func TestOpFailedOneShotAndCollapse(t *testing.T) {
	r := newRig(t)
	if err := r.store.SetPublicURL(context.Background(), "https://dash.lan"); err != nil {
		t.Fatal(err)
	}
	op := func(stack string, state stacks.OpState) []string {
		t.Helper()
		r.s.handleOperation(context.Background(), stacks.Operation{ID: "op1", Stack: stack, Action: "pull",
			State: state, ExitCode: 1, Error: "no such image\nmore", StartedAt: r.clock.Now().Add(-time.Minute), EndedAt: r.clock.Now()})
		r.settle()
		r.box.mu.Lock()
		if n := len(r.box.got); n > 0 {
			ev := r.box.got[n-1].ev
			r.box.mu.Unlock()
			r.box.take()
			return []string{ev.Message, ev.URL}
		}
		r.box.mu.Unlock()
		return nil
	}
	for _, s := range []stacks.OpState{stacks.OpSucceeded, stacks.OpCancelled} {
		if got := op("media", s); got != nil {
			t.Fatalf("%s sent %q", s, got)
		}
	}
	for _, key := range []string{"", "host:backup", "gone"} {
		if got := op(key, stacks.OpFailed); got != nil {
			t.Fatalf("%q sent %q", key, got)
		}
	}
	got := op("media", stacks.OpFailed)
	if len(got) != 2 || got[0] != "media: docker compose pull failed (exit 1): no such image" ||
		got[1] != "https://dash.lan/stacks/media?tab=operations&op=op1" {
		t.Fatalf("first = %q", got)
	}
	r.clock.Advance(time.Minute)
	if got := op("media", stacks.OpFailed); got != nil {
		t.Fatalf("repeat sent %q", got)
	}
	if got := op("media", stacks.OpFailed); got != nil {
		t.Fatalf("repeat sent %q", got)
	}
	if got := op("web", stacks.OpTimedOut); got == nil || got[0] != "web: docker compose pull timed out after 1m" {
		t.Fatalf("other stack = %q", got)
	}
	r.clock.Advance(10 * time.Minute)
	if got := op("media", stacks.OpFailed); got == nil || got[0] != "media: docker compose pull failed (exit 1): no such image — failed again (3× in 10m)" {
		t.Fatalf("after the window = %q", got)
	}
}

func TestDetectorIdleWhenNoChannel(t *testing.T) {
	r := newRigAt(t, newTestStore(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.s.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for range 10 {
		time.Sleep(2 * time.Millisecond)
		r.clock.Advance(30 * time.Second)
	}
	r.s.OperationFinished(stacks.Operation{Stack: "media", Action: "up", State: stacks.OpFailed})
	time.Sleep(20 * time.Millisecond)
	r.mu.Lock()
	subs := r.subs
	r.mu.Unlock()
	if n := r.alerts.count(); n != 0 || subs != 0 || r.box.tries() != 0 {
		t.Fatalf("idle notifier made %d alert calls, %d subscriptions, %d sends", n, subs, r.box.tries())
	}
}

// Run evaluates when a first channel appears, on its tick and soon after a
// health event.
func TestRunEvaluatesOnEnableTickAndEvent(t *testing.T) {
	r := newRigAt(t, newTestStore(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.s.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	// The loop has started once it takes an operation off the queue.
	r.s.OperationFinished(stacks.Operation{})
	r.eventually("loop running", func() bool { return len(r.s.ops) == 0 })
	r.addChannel("phone", "info")
	r.s.Reconfigure()
	r.eventually("first evaluation", func() bool { return r.alerts.count() == 1 })
	r.eventually("tick armed", func() bool { return r.clock.waiting(30*time.Second) == 1 })
	r.clock.Advance(30 * time.Second)
	r.eventually("tick evaluation", func() bool { return r.alerts.count() == 2 })
	r.events <- engine.Event{Action: "start"}
	r.events <- engine.Event{Action: "health_status", Health: "unhealthy"}
	r.eventually("debounce armed", func() bool { return r.clock.waiting(2*time.Second) == 1 })
	r.clock.Advance(2 * time.Second)
	r.eventually("woken evaluation", func() bool { return r.alerts.count() == 3 })
}

// The 24 h restart count outlives a stop, and restart_loop has no grace: the
// stopped stack must still say nothing, now or when the count drops.
func TestStopOfACrashLoopingStackSendsNothing(t *testing.T) {
	r := newRig(t)
	loop := alert("restart_loop", "media", "app")
	r.alerts.set(loop)
	want(t, r.tick(0), "1 open restart_loop media/app")
	r.s.handleOperation(context.Background(), stacks.Operation{Stack: "media", Action: "stop", State: stacks.OpSucceeded})
	want(t, r.tick(time.Minute))
	r2 := restarted(t, r)
	r2.alerts.set(loop)
	want(t, r2.tick(time.Hour))
	r2.alerts.set()
	want(t, r2.tick(time.Minute))
	want(t, r2.tick(time.Hour))
	r2.alerts.set(loop) // a new loop is news again
	want(t, r2.tick(time.Hour), "1 open restart_loop media/app")
}

// Stopped and started again between two checks: it must be able to alert.
func TestUpAfterStopCanAlertAgain(t *testing.T) {
	r := openRig(t)
	ctx := context.Background()
	r.s.handleOperation(ctx, stacks.Operation{Stack: "media", Action: "stop", State: stacks.OpSucceeded})
	r.s.handleOperation(ctx, stacks.Operation{Stack: "media", Action: "up", State: stacks.OpSucceeded})
	want(t, r.tick(time.Minute))
	want(t, r.tick(2*time.Minute), "1 open unhealthy media/app")
}

// The clock was ahead when the incident was stored and has since been
// corrected: the recovery must not wait until that future moment.
func TestStoredTimesInTheFutureDoNotFreezeAnIncident(t *testing.T) {
	old := openRig(t)
	old.alerts.set()
	want(t, old.tick(time.Minute)) // clearing
	old.s.disp.stopAll()
	r := newRigAt(t, old.store)
	r.clock.now = old.clock.Now().Add(-365 * 24 * time.Hour)
	r.start()
	want(t, r.tick(0))
	want(t, r.tick(2*time.Minute), "1 recovered unhealthy media/app")
}

// The restart scan lags by a minute, so a stack stopped soon after it began to
// crash first counts as a loop when it is already stopped.
func TestLoopFirstCountedAfterADeliberateStopSendsNothing(t *testing.T) {
	r := newRig(t)
	want(t, r.tick(0))
	r.s.handleOperation(context.Background(), stacks.Operation{Stack: "media", Action: "stop", State: stacks.OpSucceeded})
	r.alerts.set(alert("restart_loop", "media", "app"), alert("restart_loop", "web", "app"))
	want(t, r.tick(time.Minute), "1 open restart_loop web/app")
	want(t, r.tick(time.Hour))
}

func loopOf(restarts int) alerts.Alert {
	a := alert("restart_loop", "media", "app")
	a.Restarts = restarts
	return a
}

// After a stop and start of the same containers the old restarts still count.
// They stay quiet, but a loop that goes on is reported without waiting a day.
func TestLoopThatResumesAfterStopAndStartIsReported(t *testing.T) {
	for _, incidentBeforeStop := range []bool{true, false} {
		r := newRig(t)
		ctx := context.Background()
		if incidentBeforeStop {
			r.alerts.set(loopOf(20))
			want(t, r.tick(0), "1 open restart_loop media/app")
		}
		r.s.handleOperation(ctx, stacks.Operation{Stack: "media", Action: "stop", State: stacks.OpSucceeded})
		r.s.handleOperation(ctx, stacks.Operation{Stack: "media", Action: "start", State: stacks.OpSucceeded})
		r.alerts.set(loopOf(25)) // restarts before the stop, counted late
		want(t, r.tick(time.Minute))
		want(t, r.tick(2*time.Minute))
		r2 := restarted(t, r)
		r2.alerts.set(loopOf(25)) // fixed: it does not go on
		want(t, r2.tick(time.Hour))
		r2.alerts.set(loopOf(22)) // old restarts leave the 24 h window
		want(t, r2.tick(time.Hour))
		r2.alerts.set(loopOf(24))
		want(t, r2.tick(time.Minute))
		r2.alerts.set(loopOf(25)) // three more than 22
		want(t, r2.tick(time.Minute), "1 open restart_loop media/app")
		r2.alerts.set(loopOf(40))
		want(t, r2.tick(time.Hour))
		r2.alerts.set()
		want(t, r2.tick(time.Minute))
		want(t, r2.tick(2*time.Minute), "1 recovered restart_loop media/app")
	}
}
