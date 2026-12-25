package notify

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/alerts"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

const (
	resendAfter = 15 * time.Minute
	collapseFor = 10 * time.Minute
	// restartLag bounds how late the restart scan notices a restart.
	restartLag = 3 * time.Minute
)

// containerDerived kinds cannot be judged while Docker is unreachable.
func containerDerived(k Kind) bool { return k == KindUnhealthy || k == KindRestartLoop }

// cycle evaluates the alerts once, retries unannounced incidents and relays
// failing channels. It does nothing while no channel is enabled.
func (s *Service) cycle(ctx context.Context) {
	channels, err := s.enabledChannels(ctx)
	if err != nil {
		s.log.Warn("read notification channels", "err", err)
		return
	}
	if len(channels) == 0 {
		return
	}
	s.evaluate(ctx)
	s.relay(ctx, channels)
}

func (s *Service) evaluate(ctx context.Context) {
	// Read before the alerts: what they could not yet judge must not look
	// like a recovery.
	restartsReady := s.deps.RestartCounts != nil && s.deps.RestartCounts() != nil
	connected := s.deps.Connected()
	list, err := s.deps.Alerts.Alerts(ctx)
	if err != nil {
		s.log.Warn("read alerts for notifications", "err", err)
		return
	}
	connected = connected && s.deps.Connected()
	rules, err := s.rules(ctx)
	if err != nil {
		s.log.Warn("read notification rules", "err", err)
		return
	}

	present := map[string]alerts.Alert{}
	disconnected := !connected
	for _, a := range list {
		if i, ok := info(Kind(a.Kind)); ok && !i.oneShot {
			present[a.Key()] = a
			disconnected = disconnected || Kind(a.Kind) == KindDockerDisconnected
		}
	}

	s.book.Lock()
	defer s.book.Unlock()
	if err := s.loadIncidentsLocked(ctx); err != nil {
		s.log.Warn("read notification incidents", "err", err)
		return
	}
	for _, inc := range s.incidents {
		if inc.Kind == KindDockerDisconnected && inc.State == StateOpen {
			disconnected = true
		}
	}
	keys := slices.Collect(maps.Keys(s.incidents))
	for k := range present {
		if _, ok := s.incidents[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)

	judged := map[string]bool{}
	for _, key := range keys {
		inc, known := s.incidents[key]
		a, active := present[key]
		if !known {
			inc = Incident{Key: key, Kind: Kind(a.Kind), Stack: a.Stack, Service: a.Service, Container: a.Container}
		}
		rule := rules.resolve(inc.Stack, inc.Service, inc.Kind)
		if !rule.Enabled {
			// Muted: forgotten without a word.
			if known {
				s.dropIncidentLocked(ctx, key)
			}
			continue
		}
		switch {
		case disconnected && containerDerived(inc.Kind):
			continue
		case disconnected && inc.Kind == KindDiskLow && !active:
			continue // Docker's root is not watched while it is unreachable
		case !restartsReady && inc.Kind == KindRestartLoop:
			continue
		}
		if active {
			inc.Severity, inc.Message = a.Severity, a.Message
		}
		if !known && inc.Kind == KindRestartLoop {
			if st, ok := s.stops[inc.Stack]; ok && s.deps.Now().Sub(st.at) < restartLag {
				// The restarts were before the stop.
				now := s.deps.Now()
				inc.State, inc.FirstSeen, inc.ChangedAt, inc.ResumedAt = StateStopped, now, now, st.resumed
			}
		}
		if active {
			inc = resumeLoop(inc, a.Restarts, rule.RestartThreshold, s.deps.Now())
		}
		judged[key] = true
		s.stepLocked(ctx, inc, known, active, rule)
	}
	s.resendLocked(ctx, judged)
}

// resumeLoop lets a silenced restart loop be reported again once its stack has
// been started and the count has grown by another threshold. Without it the
// loop would stay silent until the old restarts are a day old.
func resumeLoop(inc Incident, restarts, threshold int, now time.Time) Incident {
	switch {
	case inc.State != StateStopped || inc.ResumedAt.IsZero() || now.Sub(inc.ResumedAt) < restartLag:
		// Not started again, or restarts from before may still be missing.
	case inc.RestartBase == 0 || restarts < inc.RestartBase:
		inc.RestartBase = restarts
	case restarts-inc.RestartBase >= threshold:
		inc.State, inc.ResumedAt, inc.RestartBase = StateClosed, time.Time{}, 0
	}
	return inc
}

// stepLocked advances one incident, persists it and only then sends.
func (s *Service) stepLocked(ctx context.Context, inc Incident, known, active bool, rule Effective) {
	next, transitions := Step(inc, active, rule, s.deps.Now())
	key := inc.Key
	gone := next.State == StateClosed && len(next.FlapChanges) == 0
	if !known && gone {
		return
	}
	if known && !gone && len(transitions) == 0 && sameIncident(s.incidents[key], next) {
		return
	}
	var recipients []int64
	var err error
	for _, t := range transitions {
		if t.Type == EventRecovered {
			if recipients, err = s.store.IncidentChannels(ctx, key); err != nil {
				s.log.Warn("read notification recipients", "err", err)
				return
			}
		}
	}
	if gone {
		err = s.store.DeleteIncident(ctx, key)
	} else {
		err = s.store.SaveIncident(ctx, next)
	}
	for _, t := range transitions {
		// A new episode has been heard by nobody; a finished one is over.
		if err == nil && !gone && (t.Type == EventOpen || t.Type == EventRecovered) {
			err = s.store.ForgetDeliveries(ctx, key)
		}
	}
	if err != nil {
		// Nothing is sent without a record, or a restart would send it again.
		s.log.Error("save notification incident; retrying at the next check", "err", err)
		return
	}
	if gone {
		delete(s.incidents, key)
		delete(s.sentAt, key)
	} else {
		s.incidents[key] = next
	}
	recovered := slices.ContainsFunc(transitions, func(t Transition) bool { return t.Type == EventRecovered })
	if gone || recovered {
		s.disp.purge(key, recovered)
	}
	for _, t := range transitions {
		ev := s.incidentEvent(ctx, next, t, rule)
		if t.Type != EventRecovered {
			s.announce(ctx, key, ev)
			continue
		}
		for _, id := range recipients {
			s.disp.enqueue(id, &job{ev: ev, key: key})
		}
	}
}

func sameIncident(a, b Incident) bool {
	return a.State == b.State && a.Active == b.Active && a.Message == b.Message && a.Severity == b.Severity &&
		a.ChangedAt.Equal(b.ChangedAt) && a.MutedUntil.Equal(b.MutedUntil) && len(a.FlapChanges) == len(b.FlapChanges) &&
		a.ResumedAt.Equal(b.ResumedAt) && a.RestartBase == b.RestartBase
}

// announce queues an open or flapping event for every channel that wants it.
func (s *Service) announce(ctx context.Context, key string, ev Event) {
	channels, err := s.enabledChannels(ctx)
	if err != nil {
		s.log.Warn("read notification channels", "err", err)
		return
	}
	if key != "" {
		s.sentAt[key] = s.deps.Now()
	}
	for _, c := range channels {
		if severityRank(ev.Severity) >= severityRank(c.MinSeverity) {
			s.disp.enqueue(c.ID, &job{ev: ev, key: key})
		}
	}
}

func severityRank(s string) int {
	switch s {
	case alerts.SeverityDanger:
		return 2
	case alerts.SeverityWarning:
		return 1
	}
	return 0
}

// resendLocked retries an open incident no channel has accepted: one that was
// queued at shutdown, or failed while the network was down.
func (s *Service) resendLocked(ctx context.Context, judged map[string]bool) {
	unnotified, err := s.store.Unnotified(ctx)
	if err != nil {
		s.log.Warn("read unannounced incidents", "err", err)
		return
	}
	now := s.deps.Now()
	for _, key := range slices.Sorted(maps.Keys(unnotified)) {
		inc, ok := s.incidents[key]
		last, sent := s.sentAt[key]
		if !ok || !judged[key] || s.disp.pending(key) || (sent && now.Sub(last) < resendAfter) {
			continue
		}
		s.announce(ctx, key, s.incidentEvent(ctx, inc, Transition{EventOpen, now}, Effective{}))
	}
}

func (s *Service) incidentEvent(ctx context.Context, inc Incident, t Transition, rule Effective) Event {
	ev := Event{
		Type: t.Type, Kind: inc.Kind, Severity: inc.Severity, Stack: inc.Stack, Service: inc.Service,
		Container: inc.Container, Message: inc.Message, Since: inc.FirstSeen, At: t.At,
		Silent: silent(t.Type, inc.Severity), URL: s.stackURL(ctx, inc.Stack),
	}
	if t.Type == EventFlapping {
		name := subject(ev)
		if name == "" {
			name = kindTitles[ev.Kind]
		}
		ev.Message = fmt.Sprintf("%s is flapping (%d changes in %s); muted until stable",
			name, rule.FlapCount+1, shortDuration(rule.FlapWindow))
	}
	return ev
}

func (s *Service) stackURL(ctx context.Context, stack string) string {
	if stack == "" {
		return ""
	}
	base, err := s.store.PublicURL(ctx)
	if err != nil || base == "" {
		return ""
	}
	return base + "/stacks/" + url.PathEscape(stack)
}

func (s *Service) loadIncidentsLocked(ctx context.Context) error {
	if s.incidents != nil {
		return nil
	}
	list, err := s.store.Incidents(ctx)
	if err != nil {
		return err
	}
	// The clock may have been ahead when these were stored. A time in the
	// future would keep the incident waiting until then.
	now := s.deps.Now()
	past := func(t *time.Time) {
		if t.After(now) {
			*t = now
		}
	}
	s.incidents = map[string]Incident{}
	for _, i := range list {
		past(&i.FirstSeen)
		past(&i.ChangedAt)
		past(&i.ResumedAt)
		for n := range i.FlapChanges {
			past(&i.FlapChanges[n])
		}
		s.incidents[i.Key] = i
	}
	return nil
}

func (s *Service) dropIncidentLocked(ctx context.Context, key string) {
	if err := s.store.DeleteIncident(ctx, key); err != nil {
		s.log.Warn("delete notification incident", "err", err)
		return
	}
	delete(s.incidents, key)
	delete(s.sentAt, key)
	s.disp.purge(key, false)
}

// opCount collapses repeated failures of one stack and action.
type opCount struct {
	since time.Time
	n     int
}

// composeActions are the operation names that are compose commands.
var composeActions = []string{"up", "down", "stop", "start", "restart", "pull"}

// handleOperation reacts to a finished operation: a failure is announced, a
// deliberate stop ends the stack's incidents silently.
func (s *Service) handleOperation(ctx context.Context, op stacks.Operation) {
	// Other packages use keys such as "host:backup" that are not stacks.
	if stacks.ValidateName(op.Stack) != nil {
		return
	}
	switch op.State {
	case stacks.OpSucceeded:
		switch op.Action {
		case "stop", "down", "remove":
			s.silenceStopped(ctx, op.Stack, op.Service)
		case "up", "start", "restart", "update", "rollback":
			s.resumeStarted(ctx, op.Stack, op.Service)
		}
		return
	case stacks.OpFailed, stacks.OpTimedOut:
	default:
		return
	}
	channels, err := s.enabledChannels(ctx)
	if err != nil || len(channels) == 0 {
		return
	}
	if s.deps.StackExists != nil && !s.deps.StackExists(ctx, op.Stack) {
		return
	}
	rules, err := s.rules(ctx)
	if err != nil {
		s.log.Warn("read notification rules", "err", err)
		return
	}
	if !rules.resolve(op.Stack, "", KindOpFailed).Enabled {
		return
	}

	now := s.deps.Now()
	s.book.Lock()
	defer s.book.Unlock()
	key := op.Stack + "|" + op.Action
	prev := s.failures[key]
	if prev != nil && now.Sub(prev.since) < collapseFor {
		prev.n++
		return
	}
	s.failures[key] = &opCount{since: now, n: 1}

	action := op.Action
	if slices.Contains(composeActions, action) {
		action = "docker compose " + action
	}
	msg := op.Stack + ": " + action + " failed"
	if op.State == stacks.OpTimedOut {
		msg = op.Stack + ": " + action + " timed out after " + shortDuration(op.EndedAt.Sub(op.StartedAt))
	} else {
		if op.ExitCode >= 0 {
			msg += fmt.Sprintf(" (exit %d)", op.ExitCode)
		}
		if first, _, _ := strings.Cut(strings.TrimSpace(op.Error), "\n"); first != "" {
			msg += ": " + truncate(first, maxDescriptionRunes)
		}
	}
	if prev != nil && prev.n > 1 {
		msg += fmt.Sprintf(" — failed again (%d× in 10m)", prev.n)
	}
	link := s.stackURL(ctx, op.Stack)
	if link != "" {
		link += "?tab=operations&op=" + url.QueryEscape(op.ID)
	}
	s.announce(ctx, "", Event{
		Type: EventOpen, Kind: KindOpFailed, Severity: alerts.SeverityDanger, Stack: op.Stack, Service: op.Service,
		Message: msg, At: now, URL: link,
	})
}

// eachStopped visits the container incidents of a stack, or of one service.
// The caller holds book.
func (s *Service) eachStopped(ctx context.Context, stack, service string, visit func(string, Incident)) {
	if err := s.loadIncidentsLocked(ctx); err != nil {
		s.log.Warn("read notification incidents", "err", err)
		return
	}
	for key, inc := range s.incidents {
		if inc.Stack == stack && containerDerived(inc.Kind) && (service == "" || inc.Service == service) {
			visit(key, inc)
		}
	}
}

// stop remembers a deliberate stop while restarts from before it may still turn
// up in the scan.
type stop struct{ at, resumed time.Time }

// silenceStopped quietens the container problems of a stack that was stopped
// on purpose. The incidents are kept rather than deleted: a restart loop is
// still reported for a stopped container, and must not count as new.
func (s *Service) silenceStopped(ctx context.Context, stack, service string) {
	s.book.Lock()
	defer s.book.Unlock()
	now := s.deps.Now()
	maps.DeleteFunc(s.stops, func(_ string, st stop) bool { return now.Sub(st.at) >= restartLag })
	s.stops[stack] = stop{at: now}
	s.eachStopped(ctx, stack, service, func(key string, inc Incident) {
		if inc.State == StateClosed {
			return
		}
		inc.State, inc.ResumedAt, inc.RestartBase = StateStopped, time.Time{}, 0
		if err := s.store.SaveIncident(ctx, inc); err != nil {
			s.log.Warn("save notification incident", "err", err)
			return
		}
		s.incidents[key] = inc
		s.disp.purge(key, false)
	})
	s.deps.Alerts.Invalidate()
}

// resumeStarted lets a started stack report ill health afresh. A restart loop
// is reported again only for restarts after this start; see resumeLoop.
func (s *Service) resumeStarted(ctx context.Context, stack, service string) {
	s.book.Lock()
	defer s.book.Unlock()
	now := s.deps.Now()
	if st, ok := s.stops[stack]; ok {
		s.stops[stack] = stop{at: st.at, resumed: now}
	}
	s.eachStopped(ctx, stack, service, func(key string, inc Incident) {
		if inc.State != StateStopped {
			return
		}
		if inc.Kind == KindUnhealthy {
			s.dropIncidentLocked(ctx, key)
			return
		}
		inc.ResumedAt, inc.RestartBase = now, 0
		if err := s.store.SaveIncident(ctx, inc); err != nil {
			s.log.Warn("save notification incident", "err", err)
			return
		}
		s.incidents[key] = inc
	})
}

// relay tells the healthy channels about one that has been failing.
func (s *Service) relay(ctx context.Context, channels []Channel) {
	now := s.deps.Now()
	for _, c := range channels {
		if c.FailingSince.IsZero() || now.Sub(c.FailingSince) < relayAfter ||
			(!c.RelayedAt.IsZero() && now.Sub(c.RelayedAt) < relayEvery) {
			continue
		}
		others := healthy(channels, c.ID)
		if len(others) == 0 {
			continue
		}
		if err := s.store.RecordRelay(ctx, c.ID, now); err != nil {
			s.log.Warn("record channel relay", "err", err)
			continue
		}
		s.tell(others, EventChannelFailing, c, fmt.Sprintf("%s %q has failed for %s: %s",
			typeName(c.Type), c.Name, shortDuration(now.Sub(c.FailingSince)), c.LastError))
	}
}

func (s *Service) tell(to []Channel, typ string, about Channel, message string) {
	for _, o := range to {
		s.disp.enqueue(o.ID, &job{ev: Event{
			Type: typ, Severity: alerts.SeverityWarning, Message: message, At: s.deps.Now(),
			Silent: true, Channel: about.Name,
		}})
	}
}

func healthy(channels []Channel, except int64) []Channel {
	var out []Channel
	for _, c := range channels {
		if c.ID != except && c.FailingSince.IsZero() {
			out = append(out, c)
		}
	}
	return out
}

func typeName(t string) string {
	if t == TypeTelegram {
		return "Telegram"
	}
	return "Webhook"
}
