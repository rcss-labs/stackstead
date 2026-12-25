//go:build linux || darwin

package host

import "syscall"

// OSDevice reports the device that holds path.
func OSDevice(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil //nolint:unconvert // int32 on darwin
}
