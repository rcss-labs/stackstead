// Package alerts derives dashboard alerts on request from state the server
// already holds. Nothing is persisted; see Engine for how "since" is kept.
package alerts

import (
	"context"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/backup"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

// Alert kinds.
const (
	KindExited             = "exited"
	KindUnhealthy          = "unhealthy"
	KindRestartLoop        = "restart_loop"
	KindPortClash          = "port_clash"
	KindOverride           = "override"
	KindParseError         = "parse_error"
	KindDockerDisconnected = "docker_disconnected"
	KindMetricsDegraded    = "metrics_degraded"
	KindBackupFailed       = "backup_failed"
	KindBackupPartial      = "backup_partial"
	KindDiskLow            = "disk_low"
	// KindNotifyFailing is shown on the dashboard and never sent.
	KindNotifyFailing = "notify_failing"
)

// Severities, most urgent first.
const (
	SeverityDanger  = "danger"
	SeverityWarning = "warning"
	SeverityInfo    = "info"
)

// Alert is one active problem. Fields that do not apply stay empty.
type Alert struct {
	Kind, Severity, Stack, Service, Container, Message string
	Since                                              time.Time
	// ExitCode and MemLimit (bytes) come from inspecting the container and are
	// set only on exited and restart_loop alerts, when the inspect succeeded.
	// MemLimit is 0 when the container has no memory limit.
	ExitCode *int
	MemLimit int64
	// Restarts in the last 24 h, set only on restart_loop alerts.
	Restarts int

	subject string // set by Engine; distinguishes alerts that share the other names
}

// Key identifies an alert returned by Engine by names, not ids, so a recreated
// container or a restarted server keeps it.
func (a Alert) Key() string {
	return strings.Join([]string{a.Kind, a.Stack, a.Service, a.Container, a.subject}, "|")
}

// ContainerInspector reads one container's inspect data; satisfied by *engine.Client.
type ContainerInspector interface {
	InspectContainer(ctx context.Context, id string) (engine.ContainerInspect, error)
}

// StackDetails lists every registered stack; satisfied by *stacks.Service.
type StackDetails interface {
	Details(ctx context.Context) ([]stacks.Detail, error)
}

// ContainerSource lists containers; satisfied by state.Cache.
type ContainerSource interface {
	Containers(ctx context.Context) ([]engine.Container, error)
}

// RestartCounts reports restarts in the last 24 h by container id; nil before
// the collector's first refresh.
type RestartCounts interface{ RestartCounts() map[string]int }

// Connectivity reports whether Docker is reachable; satisfied by state.Cache.
type Connectivity interface{ Connected() bool }

// MetricsHealth reports whether metric writes are failing; satisfied by metrics.Sampler.
type MetricsHealth interface{ Degraded() bool }

// BackupHealth reports the most recent finished backup run; satisfied by *backup.Runner.
type BackupHealth interface {
	LastRun(ctx context.Context) (backup.Run, bool, error)
}

// FailingChannel is a notification channel whose deliveries fail.
type FailingChannel struct {
	ID                int64
	Type, Name, Error string
	Since             time.Time
}

// NotifyHealth lists failing channels; satisfied by *notify.Service.
type NotifyHealth interface {
	Failing(ctx context.Context) []FailingChannel
}
