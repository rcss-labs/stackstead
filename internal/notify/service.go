package notify

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rcss-labs/stackstead/internal/alerts"
	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

const (
	checkEvery  = 30 * time.Second
	wakeAfter   = 2 * time.Second
	relayAfter  = 10 * time.Minute
	relayEvery  = 6 * time.Hour
	recentLimit = 50
)

// AlertSource is the part of *alerts.Engine the notifier reads.
type AlertSource interface {
	Alerts(ctx context.Context) ([]alerts.Alert, error)
	Invalidate()
	AssumeDiskLow(key string)
}

// Deps wires a Service.
type Deps struct {
	Store         *Store
	Alerts        AlertSource
	Connected     func() bool
	RestartCounts func() map[string]int // nil result until the first scan
	Events        func() (<-chan engine.Event, func())
	StackExists   func(ctx context.Context, name string) bool
	Version       string
	// TelegramBaseURL is for tests only; it is never set from configuration.
	TelegramBaseURL string
	Now             func() time.Time
	After           func(time.Duration) <-chan time.Time
	Logger          *slog.Logger
}

// Service detects problems and delivers notifications. It costs nothing while
// no channel is enabled.
type Service struct {
	deps      Deps
	store     *Store
	log       *slog.Logger
	senders   senderFactory
	newSender func(Channel) Sender // replaced by tests
	disp      *dispatcher

	reconfigure chan struct{}
	wake        chan struct{}
	ops         chan stacks.Operation

	// book guards the incidents against the delivery workers and the API.
	book      sync.Mutex
	incidents map[string]Incident // nil until loaded
	sentAt    map[string]time.Time
	failures  map[string]*opCount
	stops     map[string]time.Time // stack -> when it was last stopped on purpose

	mu     sync.Mutex
	cached *ruleSet
	recent []apitypes.NotificationDelivery // newest first
}

func New(deps Deps) *Service {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.After == nil {
		deps.After = time.After
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	s := &Service{
		deps: deps, store: deps.Store, log: deps.Logger,
		senders:     newSenderFactory(deps.TelegramBaseURL, deps.Version, deps.Now),
		reconfigure: make(chan struct{}, 1),
		wake:        make(chan struct{}, 1),
		ops:         make(chan stacks.Operation, 64),
		sentAt:      map[string]time.Time{},
		failures:    map[string]*opCount{},
		stops:       map[string]time.Time{},
	}
	s.newSender = s.senders.sender
	s.disp = &dispatcher{after: deps.After, send: s.send, done: s.delivered, workers: map[int64]*worker{}}
	return s
}

// start readies the workers and restores state that must survive a restart.
func (s *Service) start(ctx context.Context) {
	s.disp.mu.Lock()
	s.disp.ctx = ctx
	s.disp.mu.Unlock()
	list, err := s.store.Incidents(ctx)
	if err != nil {
		s.log.Warn("read notification incidents", "err", err)
		return
	}
	for _, i := range list {
		if i.Kind == KindDiskLow && i.State != StateClosed && i.State != StatePending {
			s.deps.Alerts.AssumeDiskLow(i.Key)
		}
	}
	s.deps.Alerts.Invalidate()
}

// Run detects and delivers until ctx is cancelled. Without an enabled channel
// it only waits: no timer, no event subscription, no Docker call.
func (s *Service) Run(ctx context.Context) {
	s.start(ctx)
	var (
		tick, soon  <-chan time.Time
		events      <-chan engine.Event
		unsubscribe func()
		enabled     bool
	)
	subscribe := func() {
		if s.deps.Events != nil {
			events, unsubscribe = s.deps.Events()
		}
	}
	stopEvents := func() {
		if unsubscribe != nil {
			unsubscribe()
		}
		events, unsubscribe = nil, nil
	}
	defer func() {
		stopEvents()
		s.disp.stopAll()
	}()
	arm := func() {
		if enabled && soon == nil {
			soon = s.deps.After(wakeAfter)
		}
	}
	check := func() {
		s.cycle(ctx)
		tick = s.deps.After(checkEvery)
	}
	configure := func() {
		channels, err := s.enabledChannels(ctx)
		if err != nil {
			s.log.Warn("read notification channels", "err", err)
			return
		}
		ids := map[int64]bool{}
		for _, c := range channels {
			ids[c.ID] = true
		}
		s.disp.keep(ids)
		was := enabled
		enabled = len(channels) > 0
		switch {
		case !enabled:
			stopEvents()
			tick, soon = nil, nil
		case !was:
			subscribe()
			check()
		default:
			arm()
		}
	}
	configure()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.reconfigure:
			configure()
		case <-tick:
			check()
		case <-soon:
			soon = nil
			s.cycle(ctx)
		case <-s.wake:
			arm()
		case ev, ok := <-events:
			if !ok { // the cache drops a subscriber that falls behind
				subscribe()
				arm()
				continue
			}
			if ev.Action == "die" || ev.Action == "oom" || strings.HasPrefix(ev.Action, "health_status") {
				arm()
			}
		case op := <-s.ops:
			s.handleOperation(ctx, op)
			arm()
		}
	}
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Reconfigure makes Run re-read the channels.
func (s *Service) Reconfigure() { signal(s.reconfigure) }

// OperationFinished is registered with stacks.Ops.OnFinish; it never blocks.
func (s *Service) OperationFinished(op stacks.Operation) {
	select {
	case s.ops <- op:
	default:
		s.log.Warn("notification queue full; operation result dropped", "stack", op.Stack, "action", op.Action)
	}
}

func (s *Service) enabledChannels(ctx context.Context) ([]Channel, error) {
	all, err := s.store.Channels(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(c Channel) bool { return !c.Enabled }), nil
}

// send makes one attempt with the channel as it is configured now.
func (s *Service) send(ctx context.Context, channel int64, ev Event) error {
	c, err := s.store.Channel(ctx, channel)
	if err != nil {
		return err
	}
	if !c.Enabled {
		return ErrNotFound
	}
	return s.newSender(c).Send(ctx, ev)
}

// delivered records the final outcome of a job.
func (s *Service) delivered(ctx context.Context, channel int64, j *job, sendErr error) {
	now := s.deps.Now()
	c, err := s.store.Channel(ctx, channel)
	if err != nil {
		return
	}
	s.record(channel, j.ev, now, sendErr)
	relayed := j.ev.Type == EventChannelFailing || j.ev.Type == EventChannelRecovered
	if sendErr != nil {
		s.log.Warn("notification not delivered", "channel", c.Name, "err", sendErr)
		if relayed {
			err = s.store.RecordError(ctx, channel, now, sendErr.Error())
		} else {
			err = s.store.RecordFailure(ctx, channel, now, sendErr.Error())
		}
		if err != nil {
			s.log.Warn("record delivery failure", "err", err)
		}
		return
	}
	s.succeeded(ctx, c, now)
	if j.key == "" || (j.ev.Type != EventOpen && j.ev.Type != EventFlapping) {
		return
	}
	s.book.Lock()
	defer s.book.Unlock()
	if inc, ok := s.incidents[j.key]; ok && inc.State != StateClosed && inc.State != StatePending {
		if err := s.store.RecordDelivery(ctx, j.key, channel, now); err != nil {
			s.log.Warn("record notification recipient", "err", err)
		}
		return
	}
	// The problem ended while this was being sent.
	if j.ev.Type == EventOpen && j.cancelled() && j.recovered {
		ev := j.ev
		ev.Type, ev.At, ev.Silent = EventRecovered, now, true
		s.disp.enqueue(channel, &job{ev: ev, key: j.key})
	}
}

// succeeded ends a failing episode of c and tells the channels that heard
// about it.
func (s *Service) succeeded(ctx context.Context, c Channel, now time.Time) {
	if err := s.store.RecordSuccess(ctx, c.ID, now); err != nil {
		s.log.Warn("record delivery", "err", err)
	}
	if !c.FailingSince.IsZero() && !c.RelayedAt.IsZero() && !c.RelayedAt.Before(c.FailingSince) {
		if channels, err := s.enabledChannels(ctx); err == nil {
			s.tell(healthy(channels, c.ID), EventChannelRecovered, c,
				typeName(c.Type)+" \""+c.Name+"\" is delivering again")
		}
	}
}

func (s *Service) record(channel int64, ev Event, at time.Time, err error) {
	d := apitypes.NotificationDelivery{At: at.UTC(), ChannelID: channel, Type: ev.Type, Kind: string(ev.Kind),
		Stack: ev.Stack, OK: err == nil}
	if err != nil {
		d.Error = err.Error()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recent = append([]apitypes.NotificationDelivery{d}, s.recent...)
	s.recent = s.recent[:min(len(s.recent), recentLimit)]
}

// Recent lists the last deliveries, newest first. It is kept in memory only.
func (s *Service) Recent() []apitypes.NotificationDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]apitypes.NotificationDelivery{}, s.recent...)
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// Status reports the channels, the current incidents and recent deliveries.
func (s *Service) Status(ctx context.Context) (apitypes.NotificationStatus, error) {
	out := apitypes.NotificationStatus{
		Channels:  []apitypes.NotificationChannelStatus{},
		Incidents: []apitypes.NotificationIncident{},
		Recent:    s.Recent(),
	}
	channels, err := s.store.Channels(ctx)
	if err != nil {
		return out, err
	}
	for _, c := range channels {
		out.Enabled = out.Enabled || c.Enabled
		queued, dropped := s.disp.stats(c.ID)
		out.Channels = append(out.Channels, apitypes.NotificationChannelStatus{
			ID: c.ID, Name: c.Name, Queued: queued, Dropped: dropped,
			LastOkAt: timePtr(c.LastOkAt), LastError: optional(c.LastError), FailingSince: timePtr(c.FailingSince),
		})
	}
	incidents, err := s.store.Incidents(ctx)
	if err != nil {
		return out, err
	}
	for _, i := range incidents {
		if i.State == StateClosed || i.State == StateStopped {
			continue
		}
		out.Incidents = append(out.Incidents, apitypes.NotificationIncident{
			Key: i.Key, Kind: string(i.Kind), Stack: i.Stack, Service: i.Service, State: string(i.State),
			OpenedAt: timePtr(i.OpenedAt), MutedUntil: timePtr(i.MutedUntil),
		})
	}
	return out, nil
}

// Failing lists the enabled channels that are failing, for the dashboard.
func (s *Service) Failing(ctx context.Context) []alerts.FailingChannel {
	channels, err := s.enabledChannels(ctx)
	if err != nil {
		return nil
	}
	var out []alerts.FailingChannel
	for _, c := range channels {
		if !c.FailingSince.IsZero() {
			out = append(out, alerts.FailingChannel{ID: c.ID, Type: c.Type, Name: c.Name, Error: c.LastError, Since: c.FailingSince})
		}
	}
	return out
}

// ruleSet is the stored rules, indexed.
type ruleSet map[Scope]map[Kind]RuleFields

func (r ruleSet) at(sc Scope, k Kind) RuleFields { return r[sc][k] }

func (r ruleSet) resolve(stack, service string, k Kind) Effective {
	var st, sv RuleFields
	if stack != "" {
		st = r.at(Scope{Level: LevelStack, Stack: stack}, k)
		if service != "" {
			sv = r.at(Scope{LevelService, stack, service}, k)
		}
	}
	return Resolve(r.at(Scope{Level: LevelGlobal}, k), st, sv, k)
}

// rules are cached: the alerts engine asks for thresholds per container.
func (s *Service) rules(ctx context.Context) (ruleSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != nil {
		return *s.cached, nil
	}
	rows, err := s.store.Rules(ctx)
	if err != nil {
		return nil, err
	}
	set := ruleSet{}
	for _, r := range rows {
		if set[r.Scope] == nil {
			set[r.Scope] = map[Kind]RuleFields{}
		}
		set[r.Scope][r.Kind] = r.Fields
	}
	s.cached = &set
	return set, nil
}

func (s *Service) rulesChanged() {
	s.mu.Lock()
	s.cached = nil
	s.mu.Unlock()
	s.deps.Alerts.Invalidate()
	signal(s.wake)
}

// SetRule replaces one rule; with no field set it is removed.
func (s *Service) SetRule(ctx context.Context, sc Scope, kind Kind, f RuleFields) error {
	if err := ValidateRule(sc.Level, kind, f); err != nil {
		return err
	}
	if err := s.store.PutRule(ctx, sc, kind, f); err != nil {
		return err
	}
	s.rulesChanged()
	return nil
}

// RemoveStack drops what is kept about a removed stack.
func (s *Service) RemoveStack(ctx context.Context, stack string) error {
	s.book.Lock()
	for key, inc := range s.incidents {
		if inc.Stack == stack {
			s.dropIncidentLocked(ctx, key)
		}
	}
	err := s.store.DeleteStack(ctx, stack)
	s.book.Unlock()
	s.rulesChanged()
	return err
}

// effective reads the rules outside any request; an unreadable store means the
// built-in defaults.
func (s *Service) effective(stack, service string, k Kind) Effective {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rules, err := s.rules(ctx)
	if err != nil {
		s.log.Warn("read notification rules", "err", err)
	}
	return rules.resolve(stack, service, k)
}

// RestartLoop and Disk make the Service the alerts.Thresholds resolver.
func (s *Service) RestartLoop(stack, service string) int {
	return s.effective(stack, service, KindRestartLoop).RestartThreshold
}

func (s *Service) Disk() alerts.DiskThreshold {
	e := s.effective("", "", KindDiskLow)
	return alerts.DiskThreshold{FreePercent: e.DiskFreePercent, FreeBytes: e.DiskFreeBytes}
}

var (
	_ alerts.Thresholds   = (*Service)(nil)
	_ alerts.NotifyHealth = (*Service)(nil)
)
