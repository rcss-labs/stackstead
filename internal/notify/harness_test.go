package notify

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/alerts"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/store"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
	asked  []time.Duration
}

type fakeTimer struct {
	at time.Time
	c  chan time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.asked = append(c.asked, d)
	c.timers = append(c.timers, fakeTimer{c.now.Add(d), ch})
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.timers = slices.DeleteFunc(c.timers, func(t fakeTimer) bool {
		if t.at.After(c.now) {
			return false
		}
		t.c <- c.now
		return true
	})
}

func (c *fakeClock) waiting(d time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, a := range c.asked {
		if a == d {
			n++
		}
	}
	return n
}

type fakeAlerts struct {
	mu      sync.Mutex
	list    []alerts.Alert
	calls   int
	assumed []string
}

func (f *fakeAlerts) Alerts(context.Context) ([]alerts.Alert, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return slices.Clone(f.list), nil
}
func (f *fakeAlerts) Invalidate() {}
func (f *fakeAlerts) AssumeDiskLow(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assumed = append(f.assumed, key)
}
func (f *fakeAlerts) set(list ...alerts.Alert) { f.mu.Lock(); defer f.mu.Unlock(); f.list = list }
func (f *fakeAlerts) count() int               { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

type sent struct {
	channel int64
	ev      Event
}

// outbox stands in for every channel's Sender.
type outbox struct {
	mu       sync.Mutex
	got      []sent
	attempts int
	fail     map[int64]*DeliveryError
	hang     map[int64]bool
}

type boxSender struct {
	box *outbox
	id  int64
}

func (s boxSender) Send(ctx context.Context, ev Event) error {
	b := s.box
	b.mu.Lock()
	b.attempts++
	if b.hang[s.id] {
		b.mu.Unlock()
		<-ctx.Done()
		return &DeliveryError{Msg: "cancelled"}
	}
	defer b.mu.Unlock()
	if e := b.fail[s.id]; e != nil {
		return e
	}
	b.got = append(b.got, sent{s.id, ev})
	return nil
}

// take returns and forgets what was delivered, as "channel type kind subject".
func (b *outbox) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, s := range b.got {
		out = append(out, strconv.FormatInt(s.channel, 10)+" "+s.ev.Type+" "+string(s.ev.Kind)+" "+subject(s.ev))
	}
	b.got = nil
	slices.Sort(out)
	return out
}

func (b *outbox) setFail(id int64, e *DeliveryError) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail == nil {
		b.fail = map[int64]*DeliveryError{}
	}
	b.fail[id] = e
}

func (b *outbox) tries() int { b.mu.Lock(); defer b.mu.Unlock(); return b.attempts }

type rig struct {
	t         *testing.T
	s         *Service
	store     *Store
	clock     *fakeClock
	alerts    *fakeAlerts
	box       *outbox
	connected bool
	restarts  map[string]int
	events    chan engine.Event
	subs      int
	mu        sync.Mutex
}

func newRigAt(t *testing.T, st *Store) *rig {
	t.Helper()
	r := &rig{t: t, store: st, clock: &fakeClock{now: t0}, alerts: &fakeAlerts{}, box: &outbox{},
		connected: true, restarts: map[string]int{}, events: make(chan engine.Event, 8)}
	r.s = New(Deps{
		Store: st, Alerts: r.alerts,
		Connected:     func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.connected },
		RestartCounts: func() map[string]int { r.mu.Lock(); defer r.mu.Unlock(); return r.restarts },
		Events: func() (<-chan engine.Event, func()) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.subs++
			return r.events, func() {}
		},
		StackExists: func(_ context.Context, name string) bool { return name != "gone" },
		Now:         r.clock.Now, After: r.clock.After,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	r.s.newSender = func(c Channel) Sender { return boxSender{r.box, c.ID} }
	return r
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewStore(db)
}

// newRig has one enabled channel (id 1) and has been started without its loop:
// tests drive the cycles.
func newRig(t *testing.T) *rig {
	t.Helper()
	r := newRigAt(t, newTestStore(t))
	r.addChannel("phone", "info")
	r.start()
	return r
}

func (r *rig) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.s.start(ctx)
	r.t.Cleanup(func() { cancel(); r.s.disp.stopAll() })
}

func (r *rig) addChannel(name, min string) int64 {
	r.t.Helper()
	c := telegramChannel(name)
	c.MinSeverity = min
	c, err := r.store.CreateChannel(context.Background(), c)
	if err != nil {
		r.t.Fatal(err)
	}
	return c.ID
}

func (r *rig) settle() {
	r.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for r.s.disp.busy() {
		if time.Now().After(deadline) {
			r.t.Fatal("dispatcher did not drain")
		}
		time.Sleep(time.Millisecond)
	}
}

// tick advances the clock and runs one cycle, returning what was delivered.
func (r *rig) tick(d time.Duration) []string {
	r.t.Helper()
	r.clock.Advance(d)
	r.s.cycle(context.Background())
	r.settle()
	return r.box.take()
}

func (r *rig) eventually(what string, ok func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func alert(kind, stack, service string) alerts.Alert {
	sev := "danger"
	if kind == "restart_loop" {
		sev = "warning"
	}
	a := alerts.Alert{Kind: kind, Severity: sev, Stack: stack, Service: service, Message: service + " " + kind}
	if stack != "" {
		a.Container = stack + "-" + service + "-1"
	}
	return a
}

var unhealthyApp = alert("unhealthy", "media", "app")

func want(t *testing.T, got []string, lines ...string) {
	t.Helper()
	slices.Sort(lines)
	if !slices.Equal(got, lines) {
		t.Fatalf("delivered %q, want %q", got, lines)
	}
}
