package alerts_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/alerts"
	"github.com/rcss-labs/stackstead/internal/host"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

const gib = uint64(1) << 30

type fakeDisk struct{ fs []host.FSUsage }

func (f *fakeDisk) Filesystems(context.Context) []host.FSUsage { return f.fs }

func ofKind(as []alerts.Alert, kind string) []alerts.Alert {
	var out []alerts.Alert
	for _, a := range as {
		if a.Kind == kind {
			out = append(out, a)
		}
	}
	return out
}

// A 100 GiB disk with the default lines: fire under 10 GiB (10%), clear only
// from 15 GiB (15%).
func TestDiskLowFireHoldClear(t *testing.T) {
	steps := []struct {
		free uint64
		low  bool
		why  string
	}{
		{20, false, "plenty"},
		{12, false, "between the lines, was clear"},
		{9, true, "under 10%"},
		{12, true, "between the lines, was low"},
		{14, true, "still under the clear line"},
		{15, false, "at the clear line"},
		{12, false, "between the lines again, was clear"},
	}
	r := newRig()
	disk := &fakeDisk{}
	r.engine.SetDisk(disk)
	for _, s := range steps {
		disk.fs = []host.FSUsage{{Paths: []string{"/srv/stacks"}, Free: s.free * gib, Total: 100 * gib}}
		r.clock.advance(time.Minute)
		if got := len(ofKind(r.get(t), alerts.KindDiskLow)) == 1; got != s.low {
			t.Fatalf("%s (%d GiB free): low = %v, want %v", s.why, s.free, got, s.low)
		}
	}
}

func TestDiskLowByBytesAloneNeedsBothLinesToClear(t *testing.T) {
	r := newRig()
	disk := &fakeDisk{}
	r.engine.SetDisk(disk)
	set := func(free, total uint64) bool {
		disk.fs = []host.FSUsage{{Paths: []string{"/a"}, Free: free * gib, Total: total * gib}}
		r.clock.advance(time.Minute)
		return len(ofKind(r.get(t), alerts.KindDiskLow)) == 1
	}
	if !set(4, 20) { // 20% free, but under 5 GiB
		t.Fatal("under 5 GiB must fire whatever the percentage")
	}
	if !set(6, 20) { // 30%, under 7 GiB
		t.Fatal("must stay low below 5 GiB + 2 GiB")
	}
	if set(7, 20) {
		t.Fatal("must clear once both lines are met")
	}
}

func TestDiskLowOneAlertPerFilesystem(t *testing.T) {
	r := newRig()
	r.engine.SetDisk(&fakeDisk{fs: []host.FSUsage{
		{Paths: []string{"/srv/stacks", "/var/lib/stackstead"}, Free: gib, Total: 100 * gib},
		{Paths: []string{"/var/lib/docker"}, Free: 50 * gib, Total: 100 * gib},
	}})
	got := ofKind(r.get(t), alerts.KindDiskLow)
	if len(got) != 1 || got[0].Severity != alerts.SeverityDanger {
		t.Fatalf("alerts = %+v", got)
	}
	want := "low disk on /srv/stacks, /var/lib/stackstead: 1.0 GiB free of 100.0 GiB (1%)"
	if got[0].Message != want {
		t.Errorf("message = %q, want %q", got[0].Message, want)
	}
	if !strings.HasSuffix(got[0].Key(), "|/srv/stacks") {
		t.Errorf("key = %q, want it named by the first path", got[0].Key())
	}
}

func TestAssumeDiskLowKeepsStateBetweenTheLinesAfterRestart(t *testing.T) {
	r := newRig()
	r.engine.SetDisk(&fakeDisk{fs: []host.FSUsage{{Paths: []string{"/a"}, Free: 12 * gib, Total: 100 * gib}}})
	r.engine.AssumeDiskLow("disk_low||||/a")
	if got := ofKind(r.get(t), alerts.KindDiskLow); len(got) != 1 {
		t.Fatalf("alerts = %+v, want the known problem still reported", got)
	}
}

type fakeThresholds struct {
	restart map[string]int
	disk    alerts.DiskThreshold
}

func (f fakeThresholds) RestartLoop(stack, service string) int {
	if n, ok := f.restart[stack+"/"+service]; ok {
		return n
	}
	return 3
}
func (f fakeThresholds) Disk() alerts.DiskThreshold { return f.disk }

func TestThresholdsOverridePerService(t *testing.T) {
	for _, tc := range []struct {
		name      string
		threshold int // 0: no resolver
		restarts  int
		want      bool
	}{
		{"default fires at 3", 0, 3, true},
		{"default quiet at 2", 0, 2, false},
		{"override of 10 suppresses 5", 10, 5, false},
		{"override of 1 fires at 1", 1, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			if tc.threshold > 0 {
				r.engine.SetThresholds(fakeThresholds{restart: map[string]int{"s/web": tc.threshold}})
			}
			r.det.details = []stacks.Detail{stack("s", "s", svc("web", ""))}
			r.cont.set(ctr("c1", "s-web-1", "s", "web", "running", "Up 1 minute"))
			r.restarts["c1"] = tc.restarts
			if got := len(ofKind(r.get(t), alerts.KindRestartLoop)) == 1; got != tc.want {
				t.Fatalf("restart_loop = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestKeyIsStableAcrossRecreation(t *testing.T) {
	r := newRig()
	r.cont.set(ctr("c1", "s-web-1", "s", "web", "running", "Up 1 minute (unhealthy)"))
	first := r.get(t)
	r.cont.set(ctr("c2", "s-web-1", "s", "web", "running", "Up 1 second (unhealthy)"))
	r.clock.advance(time.Minute)
	second := r.get(t)
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("alerts = %+v then %+v", first, second)
	}
	const want = "unhealthy|s|web|s-web-1|"
	if first[0].Key() != want || second[0].Key() != want {
		t.Errorf("keys = %q, %q, want %q", first[0].Key(), second[0].Key(), want)
	}
}

func TestInvalidateRecomputes(t *testing.T) {
	r := newRig()
	if got := r.get(t); len(got) != 0 {
		t.Fatalf("alerts = %+v", got)
	}
	r.degraded.v.Store(true)
	r.engine.Invalidate()
	if got := r.get(t); len(got) != 1 {
		t.Fatalf("alerts after Invalidate = %+v, want a fresh computation", got)
	}
}

type fakeNotify []alerts.FailingChannel

func (f fakeNotify) Failing(context.Context) []alerts.FailingChannel { return f }

func TestFailingChannelsAreAlerts(t *testing.T) {
	r := newRig()
	r.engine.SetNotify(fakeNotify{{ID: 2, Type: "telegram", Name: "phone", Error: "bot token rejected"}})
	got := ofKind(r.get(t), alerts.KindNotifyFailing)
	if len(got) != 1 || got[0].Severity != alerts.SeverityWarning || got[0].Message != `Telegram "phone" failing: bot token rejected` {
		t.Fatalf("alerts = %+v", got)
	}
}

// A computation that began before the change must neither answer the next call
// nor be cached: it used the old rule.
func TestInvalidateDuringAComputation(t *testing.T) {
	r := newRig()
	r.connected.v.Store(true)
	r.det.gate, r.det.entered = make(chan struct{}), make(chan struct{}, 2)
	r.cont.set(ctr("1", "web-1", "", "", "running", "Up 1 minute (unhealthy)"))
	old := make(chan struct{})
	go func() { defer close(old); _, _ = r.engine.Alerts(context.Background()) }()
	<-r.det.entered
	r.engine.Invalidate()
	next := make(chan int, 1)
	go func() { as, _ := r.engine.Alerts(context.Background()); next <- len(as) }()
	select {
	case <-r.det.entered:
	case <-time.After(2 * time.Second):
		t.Error("the next call joined the outdated computation")
	}
	close(r.det.gate)
	<-old
	if n := <-next; n != 1 {
		t.Fatalf("%d alerts, want 1", n)
	}
}
