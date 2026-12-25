package notify

import (
	"context"
	"slices"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
)

func effectiveView(e Effective) apitypes.NotificationEffective {
	seconds := func(d time.Duration) int { return int(d / time.Second) }
	return apitypes.NotificationEffective{
		Enabled: e.Enabled, GraceSeconds: seconds(e.Grace), RecoveryHoldSeconds: seconds(e.RecoveryHold),
		FlapCount: e.FlapCount, FlapWindowSeconds: seconds(e.FlapWindow), RestartThreshold: e.RestartThreshold,
		DiskFreePercent: e.DiskFreePercent, DiskFreeBytes: e.DiskFreeBytes, Source: e.Source,
	}
}

// GlobalRules returns the built-in defaults of every kind and the stored
// global fields.
func (s *Service) GlobalRules(ctx context.Context) (apitypes.NotificationRules, error) {
	out := apitypes.NotificationRules{
		Defaults: map[string]apitypes.NotificationEffective{},
		Global:   map[string]apitypes.NotificationRuleFields{},
	}
	rules, err := s.rules(ctx)
	if err != nil {
		return out, err
	}
	for _, k := range KindsAt(LevelGlobal) {
		out.Defaults[string(k)] = effectiveView(Resolve(RuleFields{}, RuleFields{}, RuleFields{}, k))
		if f := rules.at(Scope{Level: LevelGlobal}, k); f != (RuleFields{}) {
			out.Global[string(k)] = f
		}
	}
	return out, nil
}

// Cell is one rule as stored at sc, with what is in force there.
func (s *Service) Cell(ctx context.Context, sc Scope, k Kind) (apitypes.NotificationCell, error) {
	rules, err := s.rules(ctx)
	if err != nil {
		return apitypes.NotificationCell{}, err
	}
	return apitypes.NotificationCell{
		Fields: rules.at(sc, k), Effective: effectiveView(rules.resolve(sc.Stack, sc.Service, k)),
	}, nil
}

// StackRules returns the grid of one stack. services are those in its compose
// file; a stored rule for any other service is orphaned, unless the file
// could not be read.
func (s *Service) StackRules(ctx context.Context, stack string, services []string, readable bool) (apitypes.StackNotifications, error) {
	out := apitypes.StackNotifications{
		Stack:    map[string]apitypes.NotificationCell{},
		Services: map[string]map[string]apitypes.NotificationCell{},
	}
	rules, err := s.rules(ctx)
	if err != nil {
		return out, err
	}
	cells := func(sc Scope) map[string]apitypes.NotificationCell {
		m := map[string]apitypes.NotificationCell{}
		for _, k := range KindsAt(sc.Level) {
			m[string(k)] = apitypes.NotificationCell{
				Fields: rules.at(sc, k), Effective: effectiveView(rules.resolve(sc.Stack, sc.Service, k)),
				Orphaned: sc.Level == LevelService && readable && !slices.Contains(services, sc.Service),
			}
		}
		return m
	}
	out.Stack = cells(Scope{Level: LevelStack, Stack: stack})
	for _, name := range services {
		out.Services[name] = cells(Scope{LevelService, stack, name})
	}
	for sc := range rules {
		if sc.Level == LevelService && sc.Stack == stack {
			out.Services[sc.Service] = cells(sc)
		}
	}
	return out, nil
}
