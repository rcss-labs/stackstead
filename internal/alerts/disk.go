package alerts

import (
	"context"
	"fmt"
	"strings"

	"github.com/rcss-labs/stackstead/internal/host"
)

// Built-in low disk lines, and the margin a filesystem must recover past them
// before the alert clears, so a disk hovering at a line does not flap.
const (
	DefaultDiskFreePercent = 10.0
	DefaultDiskFreeBytes   = uint64(5) << 30
	diskClearPercent       = 5.0
	diskClearBytes         = uint64(2) << 30
)

// DiskThreshold fires disk_low when free space is under either line.
type DiskThreshold struct {
	FreePercent float64
	FreeBytes   uint64
}

// Thresholds resolves the configurable rule values; satisfied by
// *notify.Service, so the dashboard and notifications share one definition.
type Thresholds interface {
	RestartLoop(stack, service string) int
	Disk() DiskThreshold
}

// DiskSource lists the watched filesystems; satisfied by *host.DiskWatcher.
type DiskSource interface {
	Filesystems(ctx context.Context) []host.FSUsage
}

// SetDisk enables disk_low alerts. Call it before the first Alerts call.
func (e *Engine) SetDisk(d DiskSource) {
	e.mu.Lock()
	e.disk = d
	e.mu.Unlock()
}

// SetThresholds replaces the built-in thresholds. Call it before the first
// Alerts call.
func (e *Engine) SetThresholds(t Thresholds) {
	e.mu.Lock()
	e.thresholds = t
	e.mu.Unlock()
}

// SetNotify enables notify_failing alerts. Call it before the first Alerts
// call.
func (e *Engine) SetNotify(n NotifyHealth) {
	e.mu.Lock()
	e.notify = n
	e.mu.Unlock()
}

// AssumeDiskLow restores the hysteresis state of an alert known to have been
// active before a restart, so a disk between the lines is still reported.
func (e *Engine) AssumeDiskLow(key string) {
	e.mu.Lock()
	e.diskLow[key] = true
	e.mu.Unlock()
}

func (e *Engine) diskAlerts(ctx context.Context) []item {
	if e.disk == nil {
		return nil
	}
	th := DiskThreshold{FreePercent: DefaultDiskFreePercent, FreeBytes: DefaultDiskFreeBytes}
	if e.thresholds != nil {
		th = e.thresholds.Disk()
	}
	var out []item
	for _, fs := range e.disk.Filesystems(ctx) {
		if len(fs.Paths) == 0 || fs.Total == 0 {
			continue
		}
		pct := float64(fs.Free) / float64(fs.Total) * 100
		// The first path names the filesystem: the configured paths come
		// first and do not move, unlike device numbers.
		it := item{Alert: Alert{Kind: KindDiskLow, Severity: SeverityDanger}, subject: fs.Paths[0]}
		key := it.alert().Key()
		e.mu.Lock()
		low := pct < th.FreePercent || fs.Free < th.FreeBytes
		if !low && e.diskLow[key] {
			low = pct < th.FreePercent+diskClearPercent || fs.Free < th.FreeBytes+diskClearBytes
		}
		e.diskLow[key] = low
		e.mu.Unlock()
		if low {
			it.Message = fmt.Sprintf("low disk on %s: %s free of %s (%.0f%%)",
				strings.Join(fs.Paths, ", "), byteSize(fs.Free), byteSize(fs.Total), pct)
			out = append(out, it)
		}
	}
	return out
}

func byteSize(n uint64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	v, u := float64(n), 0
	for v >= 1024 && u < len(units)-1 {
		v /= 1024
		u++
	}
	if u == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", v, units[u])
}
