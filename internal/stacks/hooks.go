package stacks

import (
	"context"
	"slices"
)

// OnFinish registers fn to be called once for every operation that ends, with
// its final state. Hooks run in registration order on the operation's own
// goroutine, outside the lock, so they may read Ops but must not block.
func (o *Ops) OnFinish(fn func(Operation)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.onFinish = append(o.onFinish, fn)
}

// Announce tells the OnFinish hooks about work that succeeded outside the
// manager, as if an operation with that action had just ended. It is kept in
// no history and has no id.
func (o *Ops) Announce(stack, action string) {
	o.mu.Lock()
	now := o.now()
	hooks := slices.Clone(o.onFinish)
	o.mu.Unlock()
	info := Operation{Stack: stack, Action: action, State: OpSucceeded, StartedAt: now, EndedAt: now, ExitCode: -1}
	for _, fn := range hooks {
		fn(info)
	}
}

// OnRemove registers fn to be called inside the remove operation, after the
// stack has been unregistered, so other packages can drop what they keep about
// it. An error is logged and does not fail the removal.
func (s *Service) OnRemove(fn func(ctx context.Context, stack string) error) {
	s.removeMu.Lock()
	defer s.removeMu.Unlock()
	s.onRemove = append(s.onRemove, fn)
}

func (s *Service) runRemoveHooks(ctx context.Context, stack string) {
	s.removeMu.Lock()
	hooks := slices.Clone(s.onRemove)
	s.removeMu.Unlock()
	for _, fn := range hooks {
		if err := fn(ctx, stack); err != nil {
			s.log.Warn("clean up after stack removal", "stack", stack, "err", err)
		}
	}
}
