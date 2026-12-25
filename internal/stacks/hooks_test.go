package stacks_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/stacks"
)

func TestOnFinishReportsFinalStateAndMayReadOps(t *testing.T) {
	o := stacks.NewOps(0, time.Now)
	got := make(chan stacks.Operation, 2)
	for range 2 {
		o.OnFinish(func(op stacks.Operation) {
			// Called outside the lock: reading Ops here must not deadlock.
			if cur, err := o.Get(op.ID); err != nil || cur.State != stacks.OpFailed {
				t.Errorf("Get in hook = %v, %v", cur.State, err)
			}
			got <- op
		})
	}
	op, err := o.StartService("web", "up", "app", func(context.Context, func(string)) error { return errors.New("boom") })
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case fin := <-got:
			if fin.ID != op.ID || fin.State != stacks.OpFailed || fin.Error != "boom" || fin.Service != "app" {
				t.Fatalf("hook got %+v", fin)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("hook was not called")
		}
	}
}

func TestOnRemoveRunsAfterUnregisterAndNotOnFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		h := newHarness(t)
		setupWeb(t, h)
		if fail {
			h.compose.runErr = errors.New("down failed")
		}
		calls := 0
		h.svc.OnRemove(func(ctx context.Context, stack string) error {
			calls++
			if _, err := h.reg.Get(ctx, stack); !errors.Is(err, stacks.ErrStackNotFound) {
				t.Errorf("stack still registered in hook: %v", err)
			}
			return errors.New("cleanup trouble") // logged, never fails the removal
		})
		op, err := h.svc.Remove(t.Context(), "web", false)
		if err != nil {
			t.Fatal(err)
		}
		fin := wait(t, h.ops, op.ID)
		if fail && (calls != 0 || fin.State != stacks.OpFailed) {
			t.Fatalf("failed removal: calls %d, state %s", calls, fin.State)
		}
		if !fail && (calls != 1 || fin.State != stacks.OpSucceeded) {
			t.Fatalf("removal: calls %d, state %s (%s)", calls, fin.State, fin.Error)
		}
	}
}

// A backup stops a stack through the operations manager and starts it again
// outside it. Whoever was told about the stop must hear about the start too,
// or the stack counts as stopped on purpose for good.
func TestStartAfterBackupReportsTheStart(t *testing.T) {
	h := newHarness(t)
	setupWeb(t, h)
	var got []stacks.Operation
	h.ops.OnFinish(func(op stacks.Operation) { got = append(got, op) })

	if err := h.svc.StartAfterBackup(t.Context(), "web", func(string) {}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Stack != "web" || got[0].Action != "start" || got[0].State != stacks.OpSucceeded {
		t.Fatalf("hooks got %+v, want one succeeded start of web", got)
	}

	h.compose.runErr = errors.New("compose exploded")
	if err := h.svc.StartAfterBackup(t.Context(), "web", func(string) {}); err == nil {
		t.Fatal("want the compose error")
	}
	if len(got) != 1 {
		t.Fatalf("a failed start was reported as started: %+v", got[1:])
	}
}
