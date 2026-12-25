package notify

import (
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 20, 3, 0, 0, 0, time.UTC)

// run steps an incident through "minutes after t0: active or not" and returns
// what was sent, as "minute type".
type observation struct {
	min    int
	active bool
}

func run(rule Effective, obs []observation) (Incident, []string) {
	var inc Incident
	var sent []string
	for _, o := range obs {
		var ts []Transition
		inc, ts = Step(inc, o.active, rule, t0.Add(time.Duration(o.min)*time.Minute))
		for _, tr := range ts {
			sent = append(sent, tr.At.Sub(t0).String()+" "+tr.Type)
		}
	}
	return inc, sent
}

// every expands a state that holds from minute to minute inclusive.
func every(from, to int, active bool) []observation {
	var out []observation
	for m := from; m <= to; m++ {
		out = append(out, observation{m, active})
	}
	return out
}

func TestStep(t *testing.T) {
	unhealthy := Resolve(RuleFields{}, RuleFields{}, RuleFields{}, KindUnhealthy)
	docker := Resolve(RuleFields{}, RuleFields{}, RuleFields{}, KindDockerDisconnected)
	disk := Resolve(RuleFields{}, RuleFields{}, RuleFields{}, KindDiskLow)
	// Flapping without grace or hold, so each change of the input is one.
	quick := unhealthy
	quick.Grace, quick.RecoveryHold = 0, 0
	flips := []observation{{0, true}, {1, false}, {2, true}, {3, false}, {4, true}} // 5th change at minute 4

	for _, tc := range []struct {
		name  string
		rule  Effective
		obs   []observation
		sent  []string
		state State
	}{
		{"grace not reached", unhealthy, every(0, 1, true), nil, StatePending},
		{"grace reached once", unhealthy, every(0, 30, true), []string{"2m0s open"}, StateOpen},
		{"docker grace is one minute", docker, every(0, 1, true), []string{"1m0s open"}, StateOpen},
		{"disk has no grace", disk, every(0, 0, true), []string{"0s open"}, StateOpen},
		{"blip sends nothing", unhealthy, slices.Concat(every(0, 1, true), every(2, 9, false)), nil, StateClosed},
		{"back within the hold", unhealthy, slices.Concat(every(0, 3, true), every(4, 5, false), every(6, 9, true)),
			[]string{"2m0s open"}, StateOpen},
		{"recovery after the hold", unhealthy, slices.Concat(every(0, 3, true), every(4, 9, false)),
			[]string{"2m0s open", "6m0s recovered"}, StateClosed},
		{"fifth change mutes", quick, flips,
			[]string{"0s open", "1m0s recovered", "2m0s open", "3m0s recovered", "4m0s flapping"}, StateMuted},
		{"muted is silent while changing", quick, append(slices.Clone(flips), observation{20, false}, observation{40, true}, observation{60, false}, observation{89, false}),
			[]string{"0s open", "1m0s recovered", "2m0s open", "3m0s recovered", "4m0s flapping"}, StateMuted},
		{"stable and active sends open once", quick, slices.Concat(flips, every(5, 70, true)),
			[]string{"0s open", "1m0s recovered", "2m0s open", "3m0s recovered", "4m0s flapping", "34m0s open"}, StateOpen},
		{"stable and absent sends recovered once", quick, slices.Concat(flips, every(5, 70, false)),
			[]string{"0s open", "1m0s recovered", "2m0s open", "3m0s recovered", "4m0s flapping", "35m0s recovered"}, StateClosed},
		{"no reminder after a day", unhealthy, []observation{{0, true}, {2, true}, {60, true}, {1500, true}},
			[]string{"2m0s open"}, StateOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inc, sent := run(tc.rule, tc.obs)
			if !slices.Equal(sent, tc.sent) {
				t.Errorf("sent %q, want %q", sent, tc.sent)
			}
			if inc.State != tc.state {
				t.Errorf("state = %q, want %q", inc.State, tc.state)
			}
		})
	}
}

// A muted incident that was never announced as open closes silently.
func TestStepMutedNeverOpened(t *testing.T) {
	rule := Resolve(RuleFields{}, RuleFields{}, RuleFields{}, KindUnhealthy)
	inc := Incident{State: StateMuted, ChangedAt: t0}
	inc, sent := Step(inc, false, rule, t0.Add(31*time.Minute))
	if len(sent) != 0 || inc.State != StateClosed {
		t.Fatalf("sent %v state %q", sent, inc.State)
	}
}
