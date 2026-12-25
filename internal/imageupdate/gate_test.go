package imageupdate

import (
	"context"
	"strings"
	"testing"
	"time"
)

func gateFor(t *testing.T, health string, replicas int) (*env, GateResult, []string) {
	t.Helper()
	e := newEnv(t)
	img := e.build("web:1", "img", health)
	for range replicas {
		e.run("s", "web", img)
	}
	var lines []string
	res := e.svc.waitHealthy(context.Background(), "s", "web", img.imageID(), replicas, false, func(l string) { lines = append(lines, l) })
	return e, res, lines
}

func TestGate(t *testing.T) {
	for _, c := range []struct {
		health, reason string
		ok, hasCheck   bool
	}{
		{"healthy", "", true, true},
		{"unhealthy", "unhealthy", false, true},
		{"starting", "timed out", false, true},
		{"none", "", true, false},
		{"exits", "exited", false, false},
	} {
		_, got, _ := gateFor(t, c.health, 1)
		if got.OK != c.ok || got.HasHealthcheck != c.hasCheck || !strings.Contains(got.Reason, c.reason) {
			t.Errorf("%s: %+v", c.health, got)
		}
	}
}

// interval 10s, timeout 5s, retries 2: 0 + 15s×3 + 30s.
func TestGateTimeoutDerivedFromHealthcheck(t *testing.T) {
	_, got, lines := gateFor(t, "starting", 1)
	if got.Waited < 75*time.Second || got.Waited > 77*time.Second {
		t.Errorf("waited %v", got.Waited)
	}
	progress := 0
	for _, l := range lines {
		if strings.Contains(l, "waiting for healthy") {
			progress++
		}
	}
	if progress < 6 {
		t.Errorf("progress lines = %d: %v", progress, lines)
	}
}

func TestGateWaitsForEveryReplica(t *testing.T) {
	e := newEnv(t)
	good := e.build("web:1", "good", "healthy")
	e.run("s", "web", good)
	res := e.svc.waitHealthy(context.Background(), "s", "web", good.imageID(), 2, false, func(string) {})
	if res.OK {
		t.Fatal("passed with one of two replicas")
	}
	other := e.build("web:1", "other", "healthy")
	e.run("s", "web", other)
	res = e.svc.waitHealthy(context.Background(), "s", "web", good.imageID(), 2, false, func(string) {})
	if res.OK || !strings.Contains(res.Reason, "different image") {
		t.Fatalf("result = %+v", res)
	}
}

// A crash loop can look "running" at every poll; the restart count gives it away.
func TestGateFailsOnRestarts(t *testing.T) {
	_, got, _ := gateFor(t, "restarts", 1)
	if got.OK || !strings.Contains(got.Reason, "restarting") || got.Waited > 10*time.Second {
		t.Errorf("result = %+v", got)
	}
}
