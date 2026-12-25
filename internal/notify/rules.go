package notify

import (
	"time"

	"github.com/rcss-labs/stackstead/internal/alerts"
	"github.com/rcss-labs/stackstead/internal/apitypes"
)

// Kind is a notifiable problem.
type Kind string

const (
	KindUnhealthy          Kind = alerts.KindUnhealthy
	KindRestartLoop        Kind = alerts.KindRestartLoop
	KindOpFailed           Kind = "op_failed"
	KindDiskLow            Kind = alerts.KindDiskLow
	KindDockerDisconnected Kind = alerts.KindDockerDisconnected
	KindMetricsDegraded    Kind = alerts.KindMetricsDegraded
	KindParseError         Kind = alerts.KindParseError
	KindBackupFailed       Kind = alerts.KindBackupFailed
	KindBackupPartial      Kind = alerts.KindBackupPartial
)

// Rule levels, from widest to narrowest.
const (
	LevelGlobal  = "global"
	LevelStack   = "stack"
	LevelService = "service"
)

// kindInfo is the built-in behaviour of one kind. levels lists where a rule
// may be set; oneShot kinds are events without grace, hold or flapping.
type kindInfo struct {
	kind      Kind
	severity  string
	levels    []string
	defaultOn bool
	grace     time.Duration
	oneShot   bool
}

var (
	allLevels    = []string{LevelGlobal, LevelStack, LevelService}
	stackLevels  = []string{LevelGlobal, LevelStack}
	globalLevels = []string{LevelGlobal}
)

var kinds = []kindInfo{
	{kind: KindUnhealthy, severity: alerts.SeverityDanger, levels: allLevels, defaultOn: true, grace: 2 * time.Minute},
	{kind: KindRestartLoop, severity: alerts.SeverityWarning, levels: allLevels, defaultOn: true},
	{kind: KindOpFailed, severity: alerts.SeverityDanger, levels: stackLevels, defaultOn: true, oneShot: true},
	{kind: KindDiskLow, severity: alerts.SeverityDanger, levels: globalLevels, defaultOn: true},
	{kind: KindDockerDisconnected, severity: alerts.SeverityDanger, levels: globalLevels, defaultOn: true, grace: time.Minute},
	{kind: KindMetricsDegraded, severity: alerts.SeverityWarning, levels: globalLevels},
	{kind: KindParseError, severity: alerts.SeverityWarning, levels: stackLevels},
	{kind: KindBackupFailed, severity: alerts.SeverityDanger, levels: globalLevels, defaultOn: true},
	{kind: KindBackupPartial, severity: alerts.SeverityWarning, levels: globalLevels, defaultOn: true},
}

func info(k Kind) (kindInfo, bool) {
	for _, i := range kinds {
		if i.kind == k {
			return i, true
		}
	}
	return kindInfo{}, false
}

// KindsAt lists the kinds a rule may be set for at level.
func KindsAt(level string) []Kind {
	var out []Kind
	for _, i := range kinds {
		if i.allows(level) {
			out = append(out, i.kind)
		}
	}
	return out
}

func (i kindInfo) allows(level string) bool {
	for _, l := range i.levels {
		if l == level {
			return true
		}
	}
	return false
}

// RuleFields are the settings of one rule; nil inherits. Durations are whole
// seconds, as stored and as sent over the API.
type RuleFields struct {
	Enabled             *bool    `json:"enabled,omitempty"`
	GraceSeconds        *int     `json:"graceSeconds,omitempty"`
	RecoveryHoldSeconds *int     `json:"recoveryHoldSeconds,omitempty"`
	FlapCount           *int     `json:"flapCount,omitempty"`
	FlapWindowSeconds   *int     `json:"flapWindowSeconds,omitempty"`
	RestartThreshold    *int     `json:"restartThreshold,omitempty"`
	DiskFreePercent     *float64 `json:"diskFreePercent,omitempty"`
	DiskFreeBytes       *uint64  `json:"diskFreeBytes,omitempty"`
}

// Scope says where a rule applies.
type Scope struct{ Level, Stack, Service string }

// Effective is the rule in force, and where each supported field came from.
type Effective struct {
	Enabled                         bool
	Grace, RecoveryHold, FlapWindow time.Duration
	FlapCount, RestartThreshold     int
	DiskFreePercent                 float64
	DiskFreeBytes                   uint64
	Source                          map[string]string // field -> "service" | "stack" | "global" | "default"
}

const (
	defaultRecoveryHold = 2 * time.Minute
	defaultFlapCount    = 4
	defaultFlapWindow   = 30 * time.Minute
)

// supports reports whether the kind has the field.
func (i kindInfo) supports(field string) bool {
	switch field {
	case "enabled":
		return true
	case "restartThreshold":
		return i.kind == KindRestartLoop
	case "diskFreePercent", "diskFreeBytes":
		return i.kind == KindDiskLow
	}
	return !i.oneShot
}

// Resolve merges field by field: service, then stack, then global, then the
// built-in default.
func Resolve(global, stack, service RuleFields, kind Kind) Effective {
	i, _ := info(kind)
	e := Effective{Enabled: i.defaultOn, Source: map[string]string{}}
	if !i.oneShot {
		e.Grace, e.RecoveryHold, e.FlapCount, e.FlapWindow = i.grace, defaultRecoveryHold, defaultFlapCount, defaultFlapWindow
	}
	if i.supports("restartThreshold") {
		e.RestartThreshold = alerts.DefaultRestartThreshold
	}
	if i.supports("diskFreePercent") {
		e.DiskFreePercent, e.DiskFreeBytes = alerts.DefaultDiskFreePercent, alerts.DefaultDiskFreeBytes
	}
	for _, f := range []string{"enabled", "graceSeconds", "recoveryHoldSeconds", "flapCount",
		"flapWindowSeconds", "restartThreshold", "diskFreePercent", "diskFreeBytes"} {
		if i.supports(f) {
			e.Source[f] = "default"
		}
	}
	for _, l := range []struct {
		name string
		f    RuleFields
	}{{LevelGlobal, global}, {LevelStack, stack}, {LevelService, service}} {
		f := l.f
		set := func(field string) bool {
			if !i.supports(field) {
				return false
			}
			e.Source[field] = l.name
			return true
		}
		seconds := func(n int) time.Duration { return time.Duration(n) * time.Second }
		if f.Enabled != nil && set("enabled") {
			e.Enabled = *f.Enabled
		}
		if f.GraceSeconds != nil && set("graceSeconds") {
			e.Grace = seconds(*f.GraceSeconds)
		}
		if f.RecoveryHoldSeconds != nil && set("recoveryHoldSeconds") {
			e.RecoveryHold = seconds(*f.RecoveryHoldSeconds)
		}
		if f.FlapCount != nil && set("flapCount") {
			e.FlapCount = *f.FlapCount
		}
		if f.FlapWindowSeconds != nil && set("flapWindowSeconds") {
			e.FlapWindow = seconds(*f.FlapWindowSeconds)
		}
		if f.RestartThreshold != nil && set("restartThreshold") {
			e.RestartThreshold = *f.RestartThreshold
		}
		if f.DiskFreePercent != nil && set("diskFreePercent") {
			e.DiskFreePercent = *f.DiskFreePercent
		}
		if f.DiskFreeBytes != nil && set("diskFreeBytes") {
			e.DiskFreeBytes = *f.DiskFreeBytes
		}
	}
	return e
}

// ValidationError lists the fields a request got wrong.
type ValidationError struct{ Fields []apitypes.FieldError }

func (e *ValidationError) Error() string {
	if len(e.Fields) == 0 {
		return "validation failed"
	}
	return e.Fields[0].Field + ": " + e.Fields[0].Message
}

func invalid(field, message string) *ValidationError {
	return &ValidationError{Fields: []apitypes.FieldError{{Field: field, Message: message}}}
}

// ValidateRule checks that kind may be configured at level with these fields.
func ValidateRule(level string, kind Kind, f RuleFields) error {
	i, ok := info(kind)
	if !ok {
		return invalid("kind", "unknown notification kind")
	}
	if !i.allows(level) {
		return invalid("kind", "this kind cannot be set at "+level+" level")
	}
	var v ValidationError
	check := func(field string, set, inRange bool, limits string) {
		switch {
		case !set:
		case !i.supports(field):
			v.Fields = append(v.Fields, apitypes.FieldError{Field: field, Message: "not a setting of " + string(kind)})
		case !inRange:
			v.Fields = append(v.Fields, apitypes.FieldError{Field: field, Message: "must be " + limits})
		}
	}
	within := func(p *int, lo, hi int) bool { return p != nil && *p >= lo && *p <= hi }
	check("graceSeconds", f.GraceSeconds != nil, within(f.GraceSeconds, 0, 3600), "between 0 and 3600")
	check("recoveryHoldSeconds", f.RecoveryHoldSeconds != nil, within(f.RecoveryHoldSeconds, 0, 3600), "between 0 and 3600")
	check("flapCount", f.FlapCount != nil, within(f.FlapCount, 2, 50), "between 2 and 50")
	check("flapWindowSeconds", f.FlapWindowSeconds != nil, within(f.FlapWindowSeconds, 300, 21600), "between 300 and 21600")
	check("restartThreshold", f.RestartThreshold != nil, within(f.RestartThreshold, 1, 100), "between 1 and 100")
	check("diskFreePercent", f.DiskFreePercent != nil,
		f.DiskFreePercent != nil && *f.DiskFreePercent >= 1 && *f.DiskFreePercent <= 50, "between 1 and 50")
	check("diskFreeBytes", f.DiskFreeBytes != nil, f.DiskFreeBytes != nil && *f.DiskFreeBytes >= 1<<30, "at least 1 GiB")
	if len(v.Fields) > 0 {
		return &v
	}
	return nil
}
