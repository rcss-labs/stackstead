package notify

import (
	"errors"
	"testing"
	"time"
)

func ptr[T any](v T) *T { return &v }

func TestResolve(t *testing.T) {
	global := RuleFields{GraceSeconds: ptr(10), RestartThreshold: ptr(5), FlapCount: ptr(8)}
	stack := RuleFields{GraceSeconds: ptr(20), RestartThreshold: ptr(6)}
	service := RuleFields{GraceSeconds: ptr(30), Enabled: ptr(false)}
	got := Resolve(global, stack, service, KindRestartLoop)
	want := Effective{Enabled: false, Grace: 30 * time.Second, RecoveryHold: 2 * time.Minute,
		FlapCount: 8, FlapWindow: 30 * time.Minute, RestartThreshold: 6}
	if got.Enabled != want.Enabled || got.Grace != want.Grace || got.RecoveryHold != want.RecoveryHold ||
		got.FlapCount != want.FlapCount || got.FlapWindow != want.FlapWindow || got.RestartThreshold != want.RestartThreshold {
		t.Fatalf("effective = %+v", got)
	}
	for field, source := range map[string]string{"enabled": "service", "graceSeconds": "service",
		"restartThreshold": "stack", "flapCount": "global", "recoveryHoldSeconds": "default"} {
		if got.Source[field] != source {
			t.Errorf("source[%s] = %q, want %q", field, got.Source[field], source)
		}
	}
	if _, ok := got.Source["diskFreeBytes"]; ok {
		t.Error("restart_loop has no disk field")
	}
}

func TestKindDefaults(t *testing.T) {
	for _, tc := range []struct {
		kind  Kind
		on    bool
		grace time.Duration
	}{
		{KindUnhealthy, true, 2 * time.Minute},
		{KindRestartLoop, true, 0},
		{KindOpFailed, true, 0},
		{KindDiskLow, true, 0},
		{KindDockerDisconnected, true, time.Minute},
		{KindMetricsDegraded, false, 0},
		{KindParseError, false, 0},
		{KindBackupFailed, true, 0},
		{KindBackupPartial, true, 0},
	} {
		got := Resolve(RuleFields{}, RuleFields{}, RuleFields{}, tc.kind)
		if got.Enabled != tc.on || got.Grace != tc.grace {
			t.Errorf("%s: enabled %v grace %v, want %v %v", tc.kind, got.Enabled, got.Grace, tc.on, tc.grace)
		}
	}
	disk := Resolve(RuleFields{}, RuleFields{}, RuleFields{}, KindDiskLow)
	if disk.DiskFreePercent != 10 || disk.DiskFreeBytes != 5<<30 {
		t.Errorf("disk defaults = %+v", disk)
	}
	if n := Resolve(RuleFields{}, RuleFields{}, RuleFields{}, KindRestartLoop).RestartThreshold; n != 3 {
		t.Errorf("restart threshold = %d, want 3", n)
	}
}

func TestValidateRule(t *testing.T) {
	for _, tc := range []struct {
		name  string
		level string
		kind  Kind
		f     RuleFields
		field string // "" = valid
	}{
		{"service restart threshold", LevelService, KindRestartLoop, RuleFields{RestartThreshold: ptr(10)}, ""},
		{"unknown kind", LevelGlobal, "mount_problem", RuleFields{}, "kind"},
		{"never sent kind", LevelGlobal, "exited", RuleFields{}, "kind"},
		{"global only kind on a stack", LevelStack, KindDiskLow, RuleFields{}, "kind"},
		{"stack only kind on a service", LevelService, KindOpFailed, RuleFields{}, "kind"},
		{"backup on a stack", LevelStack, KindBackupFailed, RuleFields{}, "kind"},
		{"threshold on unhealthy", LevelGlobal, KindUnhealthy, RuleFields{RestartThreshold: ptr(2)}, "restartThreshold"},
		{"disk field on unhealthy", LevelGlobal, KindUnhealthy, RuleFields{DiskFreePercent: ptr(5.0)}, "diskFreePercent"},
		{"grace on one-shot", LevelGlobal, KindOpFailed, RuleFields{GraceSeconds: ptr(1)}, "graceSeconds"},
		{"grace too long", LevelGlobal, KindUnhealthy, RuleFields{GraceSeconds: ptr(3601)}, "graceSeconds"},
		{"hold negative", LevelGlobal, KindUnhealthy, RuleFields{RecoveryHoldSeconds: ptr(-1)}, "recoveryHoldSeconds"},
		{"flap count", LevelGlobal, KindUnhealthy, RuleFields{FlapCount: ptr(1)}, "flapCount"},
		{"flap window", LevelGlobal, KindUnhealthy, RuleFields{FlapWindowSeconds: ptr(299)}, "flapWindowSeconds"},
		{"threshold range", LevelGlobal, KindRestartLoop, RuleFields{RestartThreshold: ptr(101)}, "restartThreshold"},
		{"disk percent range", LevelGlobal, KindDiskLow, RuleFields{DiskFreePercent: ptr(51.0)}, "diskFreePercent"},
		{"disk bytes range", LevelGlobal, KindDiskLow, RuleFields{DiskFreeBytes: ptr(uint64(1))}, "diskFreeBytes"},
	} {
		err := ValidateRule(tc.level, tc.kind, tc.f)
		if tc.field == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		var v *ValidationError
		if !errors.As(err, &v) || v.Fields[0].Field != tc.field {
			t.Errorf("%s: err = %v, want a validation error on %s", tc.name, err, tc.field)
		}
	}
}
