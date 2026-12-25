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
