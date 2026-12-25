package stacks_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/stacks"
	"github.com/rcss-labs/stackstead/internal/state"
)

// quietDocker lists its containers but reports no event, like Docker in the
// moment between a container's start and the event reaching the state cache.
type quietDocker struct {
	mu    sync.Mutex
	state string
}

func (d *quietDocker) set(state string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state = state
}

func (d *quietDocker) Containers(context.Context) ([]engine.Container, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := publishing("web", 8080)
	c.State = d.state
	return []engine.Container{c}, nil
}

func (d *quietDocker) Networks(context.Context) ([]engine.Network, error) { return nil, nil }
func (d *quietDocker) Ping(context.Context) error                         { return nil }
func (d *quietDocker) Events(context.Context, time.Time) (<-chan engine.Event, <-chan error) {
	return make(chan engine.Event), make(chan error)
}

// startingCompose starts the stack's container as `docker compose up` does.
type startingCompose struct {
	*fakeCompose
	docker *quietDocker
}

func (c *startingCompose) Run(ctx context.Context, file string, args []string, out func(string)) error {
	err := c.fakeCompose.Run(ctx, file, args, out)
	c.docker.set("running")
	return err
}

// cachedService is a stack service whose status comes from a synced
// state.Cache, wired as serve does it, with the stack "web" in state created.
func cachedService(t *testing.T) (*harness, *quietDocker) {
	t.Helper()
	h := newHarness(t)
	docker := &quietDocker{state: "created"}
	cache := state.New(docker, nil, state.Backoff{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); cache.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	for deadline := time.Now().Add(5 * time.Second); !cache.Connected(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("cache did not sync")
		}
	}
	setupWeb(t, h)
	h.svc = stacks.NewService(stacks.Deps{
		Registry: h.reg, Ops: h.ops, Compose: &startingCompose{h.compose, docker}, Engine: docker, Containers: cache,
		StacksDir: h.dir, Now: func() time.Time { return fixedNow },
	})
	return h, docker
}

func TestStatusIsCurrentAsSoonAsAnOperationEnds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(h *harness) (stacks.Operation, error)
	}{
		{"stack", func(h *harness) (stacks.Operation, error) { return h.svc.Act(t.Context(), "web", "up") }},
		{"service", func(h *harness) (stacks.Operation, error) { return h.svc.ActService(t.Context(), "web", "web", "up") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := cachedService(t)
			op, err := tc.start(h)
			if err != nil {
				t.Fatal(err)
			}
			if fin := wait(t, h.ops, op.ID); fin.State != stacks.OpSucceeded {
				t.Fatalf("up: %+v", fin)
			}
			d, err := h.svc.Get(t.Context(), "web")
			if err != nil {
				t.Fatal(err)
			}
			if d.Status != stacks.StatusRunning || d.Services[0].Containers[0].State != "running" {
				t.Fatalf("after up: status %s, containers %+v; want running", d.Status, d.Services[0].Containers)
			}
		})
	}
}
