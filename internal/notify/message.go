package notify

import (
	"fmt"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/alerts"
)

const (
	maxTextRunes = 4096
	// maxMessageRunes keeps the whole text under Telegram's limit, which counts
	// UTF-16 units, and leaves room for the link.
	maxMessageRunes = 1000
)

// Event is what a channel sends.
type Event struct {
	Type      string // EventOpen, EventRecovered, ...
	Kind      Kind
	Severity  string
	Stack     string
	Service   string
	Container string
	Message   string
	Since, At time.Time
	Silent    bool
	URL       string // "" unless a public URL is set
	Channel   string // the failing channel on channel_failing and channel_recovered
}

// silent: danger opens and tests ring; everything else arrives quietly.
func silent(typ, severity string) bool {
	switch typ {
	case EventTest:
		return false
	case EventRecovered, EventChannelRecovered, EventChannelFailing:
		return true
	}
	return severity != alerts.SeverityDanger
}

var kindTitles = map[Kind]string{
	KindUnhealthy: "unhealthy", KindRestartLoop: "restart loop", KindOpFailed: "operation failed",
	KindDiskLow: "low disk", KindDockerDisconnected: "Docker disconnected",
	KindMetricsDegraded: "metrics degraded", KindParseError: "compose file error",
	KindBackupFailed: "backup failed", KindBackupPartial: "backup partial",
}

// subject names what the event is about; "" for host-level problems.
func subject(ev Event) string {
	switch {
	case ev.Stack != "" && ev.Service != "":
		return ev.Stack + "/" + ev.Service
	case ev.Stack != "":
		return ev.Stack
	}
	return ev.Container
}

// renderText is the plain text message. No markup: names and errors are
// user-controlled.
func renderText(ev Event) string {
	ev.Message = truncate(ev.Message, maxMessageRunes)
	name := subject(ev)
	kind := kindTitles[ev.Kind]
	join := func(parts ...string) string { return strings.Join(strings.Fields(strings.Join(parts, " ")), " ") }
	icon := "🔵"
	switch ev.Severity {
	case alerts.SeverityDanger:
		icon = "🔴"
	case alerts.SeverityWarning:
		icon = "🟠"
	}
	var lines []string
	switch ev.Type {
	case EventOpen:
		lines = []string{join(icon, name, kind), ev.Message}
		if !ev.Since.IsZero() {
			lines = append(lines, fmt.Sprintf("since %s (%s)", ev.Since.Local().Format("15:04"), shortDuration(ev.At.Sub(ev.Since))))
		}
	case EventRecovered:
		title := name
		if title == "" {
			title = kind
		}
		lines = []string{join("✅", title, "recovered after", shortDuration(ev.At.Sub(ev.Since))), ev.Message}
	case EventFlapping:
		lines = []string{"🟠 " + ev.Message}
	default:
		lines = []string{icon + " " + ev.Message}
	}
	if ev.URL != "" {
		lines = append(lines, ev.URL)
	}
	return truncate(strings.Join(lines, "\n"), maxTextRunes)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// shortDuration renders 45s, 12m, 2h5m or 3d4h.
func shortDuration(d time.Duration) string {
	d = max(d, 0).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		if m := int(d.Minutes()) % 60; m > 0 {
			return fmt.Sprintf("%dh%dm", int(d.Hours()), m)
		}
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
}
