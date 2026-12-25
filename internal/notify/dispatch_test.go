package notify

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
)

func openFor(n int) Event {
	return Event{Type: EventOpen, Kind: KindUnhealthy, Severity: "danger", Message: fmt.Sprint(n)}
}

func TestDispatchRetrySchedule(t *testing.T) {
	r := newRig(t)
	r.box.setFail(1, &DeliveryError{Msg: "down"})
	r.s.disp.enqueue(1, &job{ev: openFor(1)})
	for i, delay := range []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute} {
		r.eventually("backoff", func() bool { return r.clock.waiting(delay) == 1 && r.box.tries() == i+1 })
		r.clock.Advance(delay)
	}
	r.settle()
	c, _ := r.store.Channel(context.Background(), 1)
	if r.box.tries() != 4 || c.LastError != "down" || c.FailingSince.IsZero() {
		t.Fatalf("tries %d, channel %q %v", r.box.tries(), c.LastError, c.FailingSince)
	}
	recent := r.s.Recent()
	if len(recent) != 1 || recent[0].OK || recent[0].Error != "down" {
		t.Fatalf("recent = %+v", recent)
	}
}

func TestDispatchRetryAfterIsCappedAndPermanentStops(t *testing.T) {
	r := newRig(t)
	r.box.setFail(1, &DeliveryError{Msg: "flood", RetryAfter: time.Hour})
	r.s.disp.enqueue(1, &job{ev: openFor(1)})
	r.eventually("capped wait", func() bool { return r.clock.waiting(15*time.Minute) == 1 })
	r.box.setFail(1, &DeliveryError{Permanent: true, Msg: "rejected"})
	r.clock.Advance(15 * time.Minute)
	r.settle()
	if r.box.tries() != 2 {
		t.Fatalf("tries = %d, want no retry after a permanent error", r.box.tries())
	}
}

func TestDispatchQueueOverflowDropsRecoveriesFirst(t *testing.T) {
	r := newRig(t)
	r.box.hang = map[int64]bool{1: true}
	r.s.disp.enqueue(1, &job{ev: openFor(0)})
	r.eventually("in flight", func() bool { return r.box.tries() == 1 })
	for i := 1; i <= 64; i++ {
		ev := openFor(i)
		if i == 30 || i == 40 {
			ev.Type = EventRecovered
		}
		r.s.disp.enqueue(1, &job{ev: ev})
	}
	for i := 65; i <= 67; i++ {
		r.s.disp.enqueue(1, &job{ev: openFor(i)})
	}
	queued, dropped := r.s.disp.stats(1)
	msgs := r.s.disp.queuedMessages(1)
	if queued != 64 || dropped != 3 || slices.Contains(msgs, "30") || slices.Contains(msgs, "40") ||
		slices.Contains(msgs, "1") || !slices.Contains(msgs, "2") {
		t.Fatalf("queued %d dropped %d %v", queued, dropped, msgs)
	}
}

func TestShutdownDoesNotWaitForASlowReceiver(t *testing.T) {
	r := newRigAt(t, newTestStore(t))
	r.addChannel("phone", "info")
	r.box.hang = map[int64]bool{1: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.s.Run(ctx); close(done) }()
	r.alerts.set(alert("disk_low", "", ""))
	r.s.Reconfigure()
	r.eventually("send in flight", func() bool { return r.box.tries() == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run waited on the slow receiver")
	}
}

// An open still queued when its problem ends is dropped: nobody heard of it,
// so there is nothing to recover either.
func TestStaleQueuedOpenIsDropped(t *testing.T) {
	r := newRig(t)
	r.box.setFail(1, &DeliveryError{Msg: "offline"})
	r.alerts.set(alert("disk_low", "", ""))
	r.clock.Advance(time.Second)
	r.s.cycle(context.Background())
	r.eventually("first backoff", func() bool { return r.clock.waiting(10*time.Second) == 1 })
	r.alerts.set()
	r.s.cycle(context.Background())
	r.clock.Advance(2 * time.Minute)
	r.s.cycle(context.Background())
	r.box.setFail(1, nil)
	r.clock.Advance(10 * time.Minute)
	r.settle()
	want(t, r.box.take())
}

func failChannel(r *rig, id int64) {
	r.t.Helper()
	r.box.setFail(id, &DeliveryError{Permanent: true, Msg: "bot token rejected"})
	r.s.disp.enqueue(id, &job{ev: openFor(1)})
	r.settle()
}

func relayRig(t *testing.T, channels int) *rig {
	t.Helper()
	r := newRigAt(t, newTestStore(t))
	for i := range channels {
		r.addChannel(fmt.Sprintf("c%d", i+1), "danger")
	}
	r.start()
	return r
}

func TestRelayTiming(t *testing.T) {
	r := relayRig(t, 2)
	failChannel(r, 1)
	want(t, r.tick(9*time.Minute))
	got := r.tick(time.Minute)
	want(t, got, "2 channel_failing  ")
	want(t, r.tick(time.Hour))
	want(t, r.tick(5*time.Hour), "2 channel_failing  ")
	r.box.setFail(1, nil)
	r.s.disp.enqueue(1, &job{ev: openFor(2)})
	r.settle()
	want(t, r.box.take(), "1 open unhealthy ", "2 channel_recovered  ")
	want(t, r.tick(time.Hour))
}

func TestRelayMessage(t *testing.T) {
	r := relayRig(t, 2)
	failChannel(r, 1)
	r.clock.Advance(10 * time.Minute)
	r.s.cycle(context.Background())
	r.settle()
	ev := r.box.got[0].ev
	if ev.Message != `Telegram "c1" has failed for 10m: bot token rejected` || !ev.Silent || ev.Severity != "warning" || ev.Channel != "c1" {
		t.Fatalf("event = %+v", ev)
	}
}

func TestNoRelayAloneOrWhenAllFail(t *testing.T) {
	r := relayRig(t, 1)
	failChannel(r, 1)
	want(t, r.tick(time.Hour))

	r = relayRig(t, 2)
	failChannel(r, 1)
	failChannel(r, 2)
	tries := r.box.tries()
	r.tick(time.Hour)
	if r.box.tries() != tries {
		t.Fatal("relayed although every channel fails")
	}
}

// A relay that cannot be delivered must not start a relay of its own.
func TestRelayFailureDoesNotCascade(t *testing.T) {
	r := relayRig(t, 3)
	failChannel(r, 1)
	r.box.setFail(2, &DeliveryError{Permanent: true, Msg: "also broken"})
	want(t, r.tick(10*time.Minute), "3 channel_failing  ")
	want(t, r.tick(time.Hour))
	if c, _ := r.store.Channel(context.Background(), 2); !c.FailingSince.IsZero() {
		t.Error("a failed relay marked the channel failing")
	}
}

func TestFailingChannelsReachTheAlerts(t *testing.T) {
	r := relayRig(t, 2)
	failChannel(r, 1)
	got := r.s.Failing(context.Background())
	if len(got) != 1 || got[0].Name != "c1" || got[0].Type != TypeTelegram || got[0].Error != "bot token rejected" {
		t.Fatalf("failing = %+v", got)
	}
}

func TestStatusAndThresholds(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.s.SetRule(ctx, Scope{LevelService, "media", "app"}, KindRestartLoop, RuleFields{RestartThreshold: ptr(9)}); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetRule(ctx, Scope{Level: LevelGlobal}, KindDiskLow, RuleFields{DiskFreePercent: ptr(20.0)}); err != nil {
		t.Fatal(err)
	}
	if r.s.RestartLoop("media", "app") != 9 || r.s.RestartLoop("media", "db") != 3 || r.s.Disk().FreePercent != 20 || r.s.Disk().FreeBytes != 5<<30 {
		t.Fatalf("thresholds %d %d %+v", r.s.RestartLoop("media", "app"), r.s.RestartLoop("media", "db"), r.s.Disk())
	}
	r.alerts.set(alert("disk_low", "", ""))
	r.tick(0)
	st, err := r.s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || len(st.Channels) != 1 || st.Channels[0].LastOkAt == nil || len(st.Incidents) != 1 ||
		st.Incidents[0].State != "open" || st.Incidents[0].OpenedAt == nil || len(st.Recent) != 1 || !st.Recent[0].OK {
		t.Fatalf("status = %+v", st)
	}
}

type sendFunc func(context.Context, Event) error

func (f sendFunc) Send(ctx context.Context, ev Event) error { return f(ctx, ev) }

// A message accepted at the moment of shutdown was heard: recording it must
// survive the cancelled context, or the next start sends it again.
func TestDeliveryAcceptedDuringShutdownIsNotRepeated(t *testing.T) {
	r := newRigAt(t, newTestStore(t))
	r.addChannel("phone", "info")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.s.start(ctx)
	r.s.newSender = func(Channel) Sender {
		return sendFunc(func(context.Context, Event) error { cancel(); return nil })
	}
	r.alerts.set(alert("disk_low", "", ""))
	r.s.cycle(context.Background())
	r.s.disp.wg.Wait()
	if open, err := r.store.Unnotified(context.Background()); err != nil || len(open) != 0 {
		t.Fatalf("unannounced after an accepted delivery: %v %v", open, err)
	}
}

// The problem ends while its message is on the wire. The receiver did get the
// open, so it must also hear the recovery.
func TestRecoveryFollowsAnOpenThatWasInFlight(t *testing.T) {
	r := newRig(t)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.s.newSender = func(c Channel) Sender {
		return sendFunc(func(ctx context.Context, ev Event) error {
			if ev.Type == EventOpen {
				once.Do(func() { close(started) })
				<-release
			}
			return boxSender{r.box, c.ID}.Send(ctx, ev)
		})
	}
	r.alerts.set(alert("disk_low", "", ""))
	r.s.cycle(context.Background())
	<-started
	r.alerts.set()
	r.s.cycle(context.Background())
	r.clock.Advance(2 * time.Minute)
	r.s.cycle(context.Background())
	close(release)
	r.settle()
	want(t, r.box.take(), "1 open disk_low ", "1 recovered disk_low ")
}

// A test of the saved settings that gets through ends the failing state;
// a test of other settings says nothing about the saved ones.
func TestSuccessfulTestEndsTheFailingState(t *testing.T) {
	r := relayRig(t, 2)
	ctx := context.Background()
	failChannel(r, 1)
	want(t, r.tick(10*time.Minute), "2 channel_failing  ")
	r.box.setFail(1, nil)
	id := int64(1)
	req := apitypes.NotificationTestRequest{ChannelID: &id, Type: TypeTelegram, Config: ChannelConfig{ChatID: "43"}}
	if err := r.s.TestChannel(ctx, req); err != nil {
		t.Fatal(err)
	}
	if len(r.s.Failing(ctx)) != 1 {
		t.Fatal("a test of another chat id cleared the failure")
	}
	r.box.take()
	req.Config.ChatID = "42"
	if err := r.s.TestChannel(ctx, req); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if f := r.s.Failing(ctx); len(f) != 0 {
		t.Fatalf("still failing after a successful test: %+v", f)
	}
	want(t, r.box.take(), "1 test  ", "2 channel_recovered  ")
}
