package apitypes

import "time"

// NotificationStatus is the GET /api/notifications/status body.
type NotificationStatus struct {
	Enabled   bool                        `json:"enabled"`
	Channels  []NotificationChannelStatus `json:"channels"`
	Incidents []NotificationIncident      `json:"incidents"`
	Recent    []NotificationDelivery      `json:"recent"` // newest first
}

type NotificationChannelStatus struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	Queued       int        `json:"queued"`
	Dropped      int        `json:"dropped"`
	LastOkAt     *time.Time `json:"lastOkAt"`
	LastError    *string    `json:"lastError"`
	FailingSince *time.Time `json:"failingSince"`
}

type NotificationIncident struct {
	Key        string     `json:"key"`
	Kind       string     `json:"kind"`
	Stack      string     `json:"stack"`
	Service    string     `json:"service"`
	State      string     `json:"state"`
	OpenedAt   *time.Time `json:"openedAt"`
	MutedUntil *time.Time `json:"mutedUntil"`
}

type NotificationDelivery struct {
	At        time.Time `json:"at"`
	ChannelID int64     `json:"channelId"`
	Type      string    `json:"type"`
	Kind      string    `json:"kind,omitempty"`
	Stack     string    `json:"stack,omitempty"`
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
}

// NotificationChannel is a channel as the API returns it: secrets only as
// "configured" and a hint.
type NotificationChannel struct {
	ID           int64                     `json:"id"`
	Name         string                    `json:"name"`
	Type         string                    `json:"type"`
	Enabled      bool                      `json:"enabled"`
	MinSeverity  string                    `json:"minSeverity"`
	Config       NotificationChannelConfig `json:"config"`
	Secrets      NotificationSecretsView   `json:"secrets"`
	CreatedAt    time.Time                 `json:"createdAt"`
	LastOkAt     *time.Time                `json:"lastOkAt"`
	LastErrorAt  *time.Time                `json:"lastErrorAt"`
	LastError    *string                   `json:"lastError"`
	FailingSince *time.Time                `json:"failingSince"`
}

// NotificationChannelConfig is the non-secret part: a Telegram chat id, or the
// names of a webhook's headers.
type NotificationChannelConfig struct {
	ChatID  string   `json:"chatId,omitempty"`
	Headers []string `json:"headers,omitempty"`
}

type NotificationSecretInfo struct {
	Configured bool   `json:"configured"`
	Hint       string `json:"hint,omitempty"`
}

type NotificationSecretsView struct {
	BotToken      *NotificationSecretInfo           `json:"botToken,omitempty"`
	URL           *NotificationSecretInfo           `json:"url,omitempty"`
	SigningSecret *NotificationSecretInfo           `json:"signingSecret,omitempty"`
	Headers       map[string]NotificationSecretInfo `json:"headers,omitempty"`
}

// NotificationSecrets are write-only: an omitted or null one keeps the stored
// value and "" clears an optional one.
type NotificationSecrets struct {
	BotToken      *string            `json:"botToken,omitempty"`
	URL           *string            `json:"url,omitempty"`
	SigningSecret *string            `json:"signingSecret,omitempty"`
	Headers       map[string]*string `json:"headers,omitempty"`
}

type NotificationChannelRequest struct {
	Name        string                    `json:"name"`
	Type        string                    `json:"type"`
	Enabled     bool                      `json:"enabled"`
	MinSeverity string                    `json:"minSeverity"`
	Config      NotificationChannelConfig `json:"config"`
	Secrets     NotificationSecrets       `json:"secrets"`
}

// NotificationTestRequest sends a test with the given settings; omitted
// secrets come from ChannelID.
type NotificationTestRequest struct {
	ChannelID *int64                    `json:"channelId,omitempty"`
	Name      string                    `json:"name,omitempty"`
	Type      string                    `json:"type"`
	Config    NotificationChannelConfig `json:"config"`
	Secrets   NotificationSecrets       `json:"secrets"`
}

type NotificationTestResult struct {
	OK bool `json:"ok"`
}

type NotificationChatsRequest struct {
	BotToken  *string `json:"botToken,omitempty"`
	ChannelID *int64  `json:"channelId,omitempty"`
}

type TelegramChat struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

type NotificationSettings struct {
	PublicURL string `json:"publicUrl"`
}

// NotificationRuleFields are the settings of one rule; absent means inherit.
type NotificationRuleFields struct {
	Enabled             *bool    `json:"enabled,omitempty"`
	GraceSeconds        *int     `json:"graceSeconds,omitempty"`
	RecoveryHoldSeconds *int     `json:"recoveryHoldSeconds,omitempty"`
	FlapCount           *int     `json:"flapCount,omitempty"`
	FlapWindowSeconds   *int     `json:"flapWindowSeconds,omitempty"`
	RestartThreshold    *int     `json:"restartThreshold,omitempty"`
	DiskFreePercent     *float64 `json:"diskFreePercent,omitempty"`
	DiskFreeBytes       *uint64  `json:"diskFreeBytes,omitempty"`
}

// NotificationEffective is the rule in force. Every field is present; a field
// the kind does not have is zero and has no source.
type NotificationEffective struct {
	Enabled             bool              `json:"enabled"`
	GraceSeconds        int               `json:"graceSeconds"`
	RecoveryHoldSeconds int               `json:"recoveryHoldSeconds"`
	FlapCount           int               `json:"flapCount"`
	FlapWindowSeconds   int               `json:"flapWindowSeconds"`
	RestartThreshold    int               `json:"restartThreshold"`
	DiskFreePercent     float64           `json:"diskFreePercent"`
	DiskFreeBytes       uint64            `json:"diskFreeBytes"`
	Source              map[string]string `json:"source"`
}

// NotificationRules has the built-in defaults and the stored global fields.
type NotificationRules struct {
	Defaults map[string]NotificationEffective  `json:"defaults"`
	Global   map[string]NotificationRuleFields `json:"global"`
}

type NotificationCell struct {
	Fields    NotificationRuleFields `json:"fields"`
	Effective NotificationEffective  `json:"effective"`
	Orphaned  bool                   `json:"orphaned,omitempty"`
}

// StackNotifications is keyed by kind, and by service then kind.
type StackNotifications struct {
	Stack    map[string]NotificationCell            `json:"stack"`
	Services map[string]map[string]NotificationCell `json:"services"`
}
