//go:build !(linux || darwin)

package host

import (
	"errors"
	"runtime"
)

// OSDevice is unsupported on this platform, so no filesystem is watched.
func OSDevice(string) (uint64, error) {
	return 0, errors.New("device lookup is not supported on " + runtime.GOOS)
}
