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
