package host

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/engine"
)

type mapStatfs map[string][2]uint64

func (m mapStatfs) Statfs(path string) (uint64, uint64, error) {
	v, ok := m[path]
	if !ok {
		return 0, 0, errors.New("nope")
	}
	return v[0], v[1], nil
}

type infoFake struct {
	root  string
	err   error
	calls int
}

func (f *infoFake) Info(context.Context) (engine.Info, error) {
	f.calls++
	return engine.Info{DockerRootDir: f.root}, f.err
}

func watcher(st mapStatfs, devs map[string]uint64, info *infoFake, connected *bool, now *time.Time) *DiskWatcher {
	return &DiskWatcher{
		Paths: []string{"/stacks", "/data"}, Docker: info, Statfs: st,
		Device: func(p string) (uint64, error) {
			d, ok := devs[p]
			if !ok {
				return 0, errors.New("no such path")
			}
			return d, nil
		},
		Connected: func() bool { return *connected },
		Now:       func() time.Time { return *now },
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestDiskWatcherGroupsByDevice(t *testing.T) {
	now, connected := time.Unix(1000, 0), true
	w := watcher(mapStatfs{"/stacks": {1, 10}, "/data": {1, 10}, "/docker": {2, 20}},
		map[string]uint64{"/stacks": 1, "/data": 1, "/docker": 2}, &infoFake{root: "/docker"}, &connected, &now)
	want := []FSUsage{{Paths: []string{"/stacks", "/data"}, Free: 1, Total: 10}, {Paths: []string{"/docker"}, Free: 2, Total: 20}}
	if got := w.Filesystems(context.Background()); !reflect.DeepEqual(got, want) {
		t.Fatalf("filesystems = %+v, want %+v", got, want)
	}
}

func TestDiskWatcherSkipsFailingPathAndDockerRootWhileDisconnected(t *testing.T) {
	now, connected := time.Unix(1000, 0), false
	info := &infoFake{root: "/docker"}
	// /data exists as a device but cannot be statted.
	w := watcher(mapStatfs{"/stacks": {1, 10}, "/docker": {2, 20}},
		map[string]uint64{"/stacks": 1, "/data": 3, "/docker": 2}, info, &connected, &now)
	want := []FSUsage{{Paths: []string{"/stacks"}, Free: 1, Total: 10}}
	if got := w.Filesystems(context.Background()); !reflect.DeepEqual(got, want) {
		t.Fatalf("filesystems = %+v, want %+v", got, want)
	}
	if info.calls != 0 {
		t.Errorf("Info called %d times while disconnected", info.calls)
	}
}

func TestDiskWatcherCaches(t *testing.T) {
	now, connected := time.Unix(1000, 0), true
	info := &infoFake{root: "/docker"}
	st := mapStatfs{"/stacks": {1, 10}, "/data": {1, 10}, "/docker": {2, 20}}
	w := watcher(st, map[string]uint64{"/stacks": 1, "/data": 1, "/docker": 2}, info, &connected, &now)
	w.Filesystems(context.Background())
	st["/stacks"] = [2]uint64{9, 10}
	now = now.Add(20 * time.Second)
	if got := w.Filesystems(context.Background()); got[0].Free != 1 {
		t.Fatalf("free = %d, want the value cached for 30 s", got[0].Free)
	}
	now = now.Add(20 * time.Second)
	if got := w.Filesystems(context.Background()); got[0].Free != 9 {
		t.Fatalf("free = %d, want a refresh after 30 s", got[0].Free)
	}
	if info.calls != 1 {
		t.Errorf("Info calls = %d, want the root dir cached for 10 min", info.calls)
	}
}
