package imageupdate

import (
	"context"
	"errors"
	"testing"

	"github.com/rcss-labs/stackstead/internal/stacks"
)

// Whoever sees an update or rollback finished must also read its result.
func TestRunRefreshesTheContainerStateBeforeItEnds(t *testing.T) {
	for health, want := range map[string]stacks.OpState{"healthy": stacks.OpSucceeded, "unhealthy": stacks.OpFailed} {
		e := newEnv(t)
		one(t, e, health)
		var composeCalls []int
		e.svc.cfg.Refresh = func(ctx context.Context) error {
			if _, bounded := ctx.Deadline(); !bounded || ctx.Err() != nil {
				t.Errorf("%s: refresh context: bounded %v, err %v", health, bounded, ctx.Err())
			}
			composeCalls = append(composeCalls, len(e.recorded()))
			return errors.New("docker is away") // logged only
		}
		op, out := e.update(t, auto("s", "web"))
		if op.State != want {
			t.Fatalf("%s: op = %+v\n%s", health, op, out)
		}
		if len(composeCalls) != 1 || composeCalls[0] != len(e.recorded()) {
			t.Errorf("%s: refreshes after %v calls, want one after all %d", health, composeCalls, len(e.recorded()))
		}
	}
}
