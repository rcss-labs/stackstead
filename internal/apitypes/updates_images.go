package apitypes

import "time"

// ImageUpdates is GET /api/updates.
type ImageUpdates struct {
	Checking        bool          `json:"checking"`
	LastRunAt       *time.Time    `json:"lastRunAt"`
	NextRunAt       *time.Time    `json:"nextRunAt"`
	IntervalSeconds int           `json:"intervalSeconds"`
	Services        []ImageUpdate `json:"services"`
}

// ImageUpdate is one service of a stack in the update centre. Current is null
// when Docker cannot tell, Available unless the status is update_available.
type ImageUpdate struct {
	Stack              string         `json:"stack"`
	Service            string         `json:"service"`
	Image              string         `json:"image"`
	Policy             string         `json:"policy"`
	Status             string         `json:"status"`
	HasHealthcheck     bool           `json:"hasHealthcheck"`
	// HealthTimeoutSeconds is the longest the health gate waits; null when
	// there is no healthcheck or no container to read it from.
	HealthTimeoutSeconds *int `json:"healthTimeoutSeconds"`
	Current            *ImageSide     `json:"current"`
	Available          *ImageSide     `json:"available"`
	ReleaseURL         string         `json:"releaseUrl"`
	NewerTags          ImageNewerTags `json:"newerTags"`
	NewerTagsTruncated bool           `json:"newerTagsTruncated"`
	TagEditable        bool           `json:"tagEditable"`
	Skipped            ImageSkip      `json:"skipped"`
	CheckedAt          *time.Time     `json:"checkedAt"`
	ErrorKind          string         `json:"errorKind"`
	Error              string         `json:"error"`
	Rollback           ImageRollback  `json:"rollback"`
	LastRun            *ImageLastRun  `json:"lastRun"`
}

// ImageSide describes one image. The labelled fields are the publisher's own
// claims.
type ImageSide struct {
	Digest        string    `json:"digest"`
	Created       time.Time `json:"created,omitzero"`
	Version       string    `json:"version"`
	Revision      string    `json:"revision"`
	Title         string    `json:"title,omitempty"`
	URL           string    `json:"url,omitempty"`
	Documentation string    `json:"documentation,omitempty"`
}

type ImageNewerTags struct {
	Patch string `json:"patch"`
	Minor string `json:"minor"`
	Major string `json:"major"`
}

type ImageSkip struct {
	Digest string `json:"digest"`
	Tag    string `json:"tag"`
}

type ImageRollback struct {
	Available bool       `json:"available"`
	Digest    string     `json:"digest,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

type ImageLastRun struct {
	Result string    `json:"result"`
	At     time.Time `json:"at"`
	OpID   string    `json:"opId"`
}

// StackImageUpdates is GET /api/stacks/{name}/updates.
type StackImageUpdates struct {
	ImageUpdates
	History []ImageUpdateRun `json:"history"`
}

type ImageUpdateRun struct {
	OpID         string            `json:"opId"`
	Action       string            `json:"action"`
	StartedAt    time.Time         `json:"startedAt"`
	EndedAt      *time.Time        `json:"endedAt"`
	Result       string            `json:"result"`
	AutoRollback bool              `json:"autoRollback"`
	Items        []ImageUpdateItem `json:"items"`
}

type ImageUpdateItem struct {
	Service    string `json:"service"`
	FromRef    string `json:"fromRef"`
	FromDigest string `json:"fromDigest"`
	ToRef      string `json:"toRef"`
	ToDigest   string `json:"toDigest"`
	Result     string `json:"result"`
	Message    string `json:"message"`
}

// ImageChanges is GET /api/stacks/{name}/services/{service}/changes.
type ImageChanges struct {
	ImageSide
	ReleaseURL string `json:"releaseUrl,omitempty"`
}
