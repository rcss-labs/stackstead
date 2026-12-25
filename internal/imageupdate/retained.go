package imageupdate

import (
	"context"
	"errors"

	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/storage"
)

// RetainedImages lists the images rollbacks need. A database failure is an
// error, never an empty list: storage then refuses to delete images.
func (s *Service) RetainedImages(ctx context.Context) ([]storage.RollbackImage, error) {
	rows, err := s.cfg.Store.Rollbacks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]storage.RollbackImage, 0, len(rows))
	for _, r := range rows {
		out = append(out, storage.RollbackImage{ID: r.ImageID, Stack: r.Stack, Service: r.Service})
	}
	return out, nil
}

// RemoveStack forgets a removed stack and drops its rollback tags. Removal is
// never forced: an image still in use only loses the tag.
func (s *Service) RemoveStack(ctx context.Context, stack string) error {
	rows, err := s.cfg.Store.Rollbacks(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		if r.Stack != stack {
			continue
		}
		if _, err := s.cfg.Engine.RemoveImage(ctx, r.RollbackRef); err != nil && !errors.Is(err, engine.ErrImageNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(append(errs, s.cfg.Store.DeleteStack(ctx, stack))...)
}
