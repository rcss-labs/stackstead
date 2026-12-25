package stacks

import "context"

// RefuseOverrides is the refusal lifecycle actions give for a compose file
// with override files next to it.
func RefuseOverrides(composePath string) error { return refuseOverrides(composePath) }

// Lifecycle refuses what Act would refuse for a stack, and returns its entry
// with the compose project compose derives now. It is for operations outside
// this package that recreate the stack's containers.
func (s *Service) Lifecycle(ctx context.Context, name string) (Entry, error) {
	e, unlock, err := s.lockedEntry(ctx, name)
	if err != nil {
		return Entry{}, err
	}
	defer unlock()
	if _, _, _, err := readFile(e); err != nil {
		return Entry{}, err
	}
	if err := refuseOverrides(e.ComposePath); err != nil {
		return Entry{}, err
	}
	if err := s.requireLifecycle(ctx); err != nil {
		return Entry{}, err
	}
	return s.refreshProject(ctx, e)
}
