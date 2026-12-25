package notify

import "time"

// State of an incident: pending -> open -> clearing -> closed, with muted for
// one that changes too often, and stopped for one whose stack was stopped on
// purpose.
type State string

const (
	StatePending  State = "pending"
	StateOpen     State = "open"
	StateClearing State = "clearing"
	StateMuted    State = "muted"
	StateClosed   State = "closed" // kept only while its changes still count towards flapping
	// StateStopped says nothing until the problem has gone once.
	StateStopped State = "stopped"
)

// Event types.
const (
	EventOpen             = "open"
	EventRecovered        = "recovered"
	EventFlapping         = "flapping"
	EventChannelFailing   = "channel_failing"
	EventChannelRecovered = "channel_recovered"
	EventTest             = "test"
)

// Incident is one problem over time, identified by the alert key.
type Incident struct {
	Key                       string
	Kind                      Kind
	Severity                  string
	Stack, Service, Container string
	Message                   string
	State                     State
	Active                    bool // whether the problem was present at the last step

	FirstSeen, OpenedAt time.Time
	ChangedAt           time.Time // when State's condition began (clearing, muted)
	NotifiedAt          time.Time // zero until a channel accepted the open
	FlapChanges         []time.Time
	MutedUntil          time.Time

	// For a restart loop whose stack was stopped and started again: when it
	// was started, and the count that is old news (0 until known).
	ResumedAt   time.Time
	RestartBase int
}

// Transition is something to send.
type Transition struct {
	Type string // EventOpen, EventRecovered or EventFlapping
	At   time.Time
}

// Step advances inc with whether its problem is present at now. It is pure:
// the caller persists the result and sends the transitions.
func Step(inc Incident, active bool, rule Effective, now time.Time) (Incident, []Transition) {
	var out []Transition
	// Copied so the caller's incident stays valid if the result is discarded.
	var changes []time.Time
	for _, c := range inc.FlapChanges {
		if now.Sub(c) < rule.FlapWindow {
			changes = append(changes, c)
		}
	}
	inc.FlapChanges = changes

	// send emits an open or recovered change, or mutes the incident when it
	// would be one change too many.
	send := func(typ string) {
		if typ == EventOpen {
			inc.State, inc.OpenedAt, inc.NotifiedAt = StateOpen, now, time.Time{}
		} else {
			inc.State = StateClosed
		}
		if len(inc.FlapChanges)+1 > rule.FlapCount {
			inc.State, inc.ChangedAt, inc.MutedUntil = StateMuted, now, now.Add(rule.FlapWindow)
			out = append(out, Transition{EventFlapping, now})
			return
		}
		inc.FlapChanges = append(inc.FlapChanges, now)
		out = append(out, Transition{typ, now})
	}

	if inc.State == StateMuted {
		if active != inc.Active {
			inc.Active, inc.ChangedAt = active, now
		}
		inc.MutedUntil = inc.ChangedAt.Add(rule.FlapWindow)
		if now.Before(inc.MutedUntil) {
			return inc, nil
		}
		inc.MutedUntil = time.Time{}
		switch {
		case active:
			inc.FlapChanges = nil
			send(EventOpen)
		case !inc.OpenedAt.IsZero():
			inc.FlapChanges = nil
			send(EventRecovered)
		default:
			inc.State = StateClosed
		}
		return inc, out
	}

	inc.Active = active
	switch inc.State {
	case StateStopped:
		if !active {
			inc.State, inc.ResumedAt, inc.RestartBase = StateClosed, time.Time{}, 0
		}
	case "", StateClosed:
		if !active {
			inc.State = StateClosed
			return inc, nil
		}
		inc.State, inc.FirstSeen, inc.ChangedAt, inc.OpenedAt = StatePending, now, now, time.Time{}
		fallthrough
	case StatePending:
		if !active {
			inc.State = StateClosed
		} else if now.Sub(inc.FirstSeen) >= rule.Grace {
			send(EventOpen)
		}
	case StateOpen, StateClearing:
		if active {
			inc.State = StateOpen
			break
		}
		if inc.State == StateOpen {
			inc.State, inc.ChangedAt = StateClearing, now
		}
		if now.Sub(inc.ChangedAt) >= rule.RecoveryHold {
			send(EventRecovered)
		}
	}
	return inc, out
}
