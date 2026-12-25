package host

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/rcss-labs/stackstead/internal/engine"
)

const (
	diskMaxAge       = 30 * time.Second
	dockerRootMaxAge = 10 * time.Minute
)

// FSUsage is one filesystem and the watched paths that live on it.
type FSUsage struct {
	Paths       []string
	Free, Total uint64
}

// DiskWatcher reads free space of the filesystems holding Paths and Docker's
// root directory, one entry per device. It works only when called.
type DiskWatcher struct {
	Paths  []string
	Docker interface {
		Info(ctx context.Context) (engine.Info, error)
	}
	Statfs    Statfser
	Device    func(path string) (uint64, error) // OSDevice in production
	Connected func() bool
	Now       func() time.Time
	Logger    *slog.Logger

	mu     sync.Mutex
	at     time.Time
	cached []FSUsage
	root   string
	rootAt time.Time
	logged map[string]bool // paths whose failure was already logged
}

// Filesystems returns the watched filesystems, cached for 30 s. A path that
// cannot be read is left out, and Docker's root while Docker is unreachable.
func (w *DiskWatcher) Filesystems(ctx context.Context) []FSUsage {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.Now()
	if !w.at.IsZero() && now.Sub(w.at) < diskMaxAge {
		return w.cached
	}
	paths := append([]string{}, w.Paths...)
	if root := w.dockerRoot(ctx, now); root != "" {
		paths = append(paths, root)
	}
	var out []FSUsage
	byDevice := map[uint64]int{}
	for _, p := range paths {
		dev, err := w.Device(p)
		if err != nil {
			w.logOnce(p, err)
			continue
		}
		if i, ok := byDevice[dev]; ok {
			out[i].Paths = append(out[i].Paths, p)
			continue
		}
		free, total, err := w.Statfs.Statfs(p)
		if err != nil {
			w.logOnce(p, err)
			continue
		}
		byDevice[dev] = len(out)
		out = append(out, FSUsage{Paths: []string{p}, Free: free, Total: total})
	}
	w.at, w.cached = now, out
	return out
}

func (w *DiskWatcher) dockerRoot(ctx context.Context, now time.Time) string {
	if w.Docker == nil || !w.Connected() {
		return ""
	}
	if w.rootAt.IsZero() || now.Sub(w.rootAt) >= dockerRootMaxAge {
		ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		// A failed read keeps the last known directory.
		if info, err := w.Docker.Info(ctx); err == nil {
			w.root, w.rootAt = info.DockerRootDir, now
		}
	}
	return w.root
}

func (w *DiskWatcher) logOnce(path string, err error) {
	if w.logged[path] {
		return
	}
	if w.logged == nil {
		w.logged = map[string]bool{}
	}
	w.logged[path] = true
	w.Logger.Info("not watching free space of path", "path", path, "err", err)
}
