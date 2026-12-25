package imageupdate

import "time"

// Bounds of the check interval.
const (
	DefaultInterval = 6 * time.Hour
	minInterval     = 3600
	maxInterval     = 604800
)

func validInterval(seconds int) bool {
	return seconds == 0 || seconds >= minInterval && seconds <= maxInterval
}
