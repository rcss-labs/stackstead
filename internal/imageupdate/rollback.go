package imageupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/rcss-labs/stackstead/internal/composefile"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/regclient"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

const fileChangedMessage = "compose file changed since the update; image restored, file not reverted"

func parseRef(image string) (string, error) {
	ref, err := regclient.ParseReference(image)
	if err != nil {
		return "", err
	}
	return ref.String(), nil
}

// halfWritten reports whether the file names the tag of an update. If the
// service still runs the earlier image, that update was cut off in between.
func (r Rollback) halfWritten(svc svcInfo) bool {
	return r.NewImage != "" && svc.literal == r.NewImage
}

// Rollback puts one service back on its retained image, as an operation.
func (s *Service) Rollback(ctx context.Context, stack, service string) (stacks.Operation, error) {
	info, err := s.preflight(ctx, stack)
	if err != nil {
		return stacks.Operation{}, err
	}
	svc, ok := info.service(service)
	if !ok {
		return stacks.Operation{}, ErrUnknownService
	}
	row, found, err := s.cfg.Store.Rollback(ctx, stack, service)
	if err != nil {
		return stacks.Operation{}, err
	}
	if !found {
		return stacks.Operation{}, &Refusal{"there is no earlier image to go back to"}
	}
	containers, err := s.cfg.Engine.Containers(ctx)
	if err != nil {
		return stacks.Operation{}, err
	}
	own := serviceContainers(containers, info.project, service)
	if len(own) > 0 && !row.halfWritten(svc) && !slices.ContainsFunc(own, func(c engine.Container) bool { return c.ImageID != row.ImageID }) {
		return stacks.Operation{}, &Refusal{service + " already runs the earlier image"}
	}
	st := &step{service: service, imageID: row.ImageID, digest: row.RepoDigest, ref: row.Ref,
		prevImage: row.PrevImage, newImage: row.NewImage, replicas: max(len(own), 1),
		// Any exit code: the failed update of a job leaves one that is not 0.
		job: s.ended(ctx, own, true)}
	st.item = Item{Service: service, FromRef: svc.image, ToRef: row.Ref, ToImage: row.ImageID, ToDigest: row.RepoDigest, Result: ResultUpdating}
	if len(own) > 0 {
		st.item.FromImage = own[0].ImageID
		if img, err := s.cfg.Engine.InspectImage(ctx, own[0].ImageID); err == nil && svc.refErr == nil {
			if d := repoDigests(img, svc.ref); len(d) > 0 {
				st.item.FromDigest = d[0]
			}
		}
	}
	return s.startRun(stack, ActionRollback, service, 1, func(ctx context.Context, opID string, out func(string)) error {
		record := context.WithoutCancel(ctx)
		id, err := s.cfg.Store.StartRun(record, opID, stack, ActionRollback, false, s.cfg.Now())
		if err != nil {
			return err
		}
		r := &run{id: id, stack: stack, entry: info.entry, project: info.project, peers: info.services, out: out, steps: []*step{st}}
		// The operation slot is held now: nothing else can move the record.
		if now, found, err := s.cfg.Store.Rollback(record, stack, service); err != nil || !found || now != row {
			return errors.Join(errors.New("the earlier image changed while the rollback was starting"), err,
				s.cfg.Store.FinishRun(record, id, "failed", s.cfg.Now()))
		}
		s.save(record, r, st)
		result := "succeeded"
		failure := s.restore(record, r, st)
		if failure != nil {
			result, failure = "failed", fmt.Errorf("%s: %w", service, failure)
		}
		if err := s.cfg.Store.FinishRun(record, id, result, s.cfg.Now()); err != nil {
			s.cfg.Log.Warn("record rollback run", "err", err)
		}
		return failure
	})
}

// restore recreates one service from its earlier image and records the
// outcome. It ignores cancellation, so a stack is never left half rolled back,
// and needs no registry unless the image was deleted.
func (s *Service) restore(ctx context.Context, r *run, st *step) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepTimeout)
	defer cancel()
	st.item.Result = ResultUpdating
	s.save(ctx, r, st)
	note, err := s.restoreImage(ctx, r, st)
	if err != nil {
		st.item.Result, st.item.Message = ResultRollbackFailed, err.Error()
		r.log(st.service, "rollback failed: %v", err)
	} else {
		st.item.Result = ResultRolledBack
		if note != "" {
			st.item.Message = note
		}
		r.log(st.service, "rolled back")
	}
	s.save(context.WithoutCancel(ctx), r, st)
	return err
}

func (s *Service) restoreImage(ctx context.Context, r *run, st *step) (string, error) {
	out := prefixed(r.out, st.service)
	repo, tag := splitImage(st.ref)
	imageID, err := s.ensureImage(ctx, r, st, repo)
	if err != nil {
		return "", err
	}
	reverted, err := s.revertFile(ctx, r, st)
	if err != nil {
		return "", err
	}

	unlock, err := s.lockRef(ctx, st.ref)
	if err != nil {
		return "", err
	}
	defer unlock()
	override := ""
	if reverted {
		if err := s.cfg.Engine.TagImage(ctx, imageID, repo, tag); err != nil {
			return "", fmt.Errorf("point %s at the earlier image: %w", st.ref, err)
		}
	} else {
		// Tagging the old image as whatever the file says now would poison that
		// tag, so compose is pointed at the retained image for this recreate only.
		if override, err = writeOverride(st.service, rollbackRepo(r.project, st.service)+":"+rollbackTag, "missing"); err != nil {
			return "", err
		}
		defer os.Remove(override)
	}
	if err := s.recreate(ctx, r, st, override, out); err != nil {
		return "", fmt.Errorf("recreate from the earlier image: %w; run `docker compose up -d %s` in the stack folder after checking the compose file", err, st.service)
	}
	unlock()
	if gate := s.waitHealthy(ctx, r.project, st.service, imageID, st.replicas, st.job, out); !gate.OK {
		return "", fmt.Errorf("the earlier image did not come up: %s", gate.Reason)
	}
	if !reverted {
		return "", errors.New(fileChangedMessage)
	}
	return s.noteSharers(ctx, r, st.ref, imageID, st.service, "the earlier image"), nil
}

// ensureImage finds the earlier image, pulling it again by digest if it was
// deleted, and keeps its rollback tag on it.
func (s *Service) ensureImage(ctx context.Context, r *run, st *step, repo string) (string, error) {
	imageID := st.imageID
	if _, err := s.cfg.Engine.InspectImage(ctx, imageID); errors.Is(err, engine.ErrImageNotFound) {
		if st.digest == "" {
			return "", errors.New("the earlier image was deleted and its digest is unknown")
		}
		ref := repo + "@" + st.digest
		r.log(st.service, "the earlier image is gone; pulling %s", ref)
		if err := s.pullByDigest(ctx, r, st.service, ref); err != nil {
			return "", fmt.Errorf("the earlier image was deleted and could not be pulled again: %w", err)
		}
		pulled, err := s.cfg.Engine.InspectImage(ctx, ref)
		if err != nil {
			return "", err
		}
		imageID = pulled.ID
	} else if err != nil {
		return "", err
	}
	if err := s.cfg.Engine.TagImage(ctx, imageID, rollbackRepo(r.project, st.service), rollbackTag); err != nil {
		return "", fmt.Errorf("tag the earlier image: %w", err)
	}
	return imageID, nil
}

// revertFile makes the compose file name the earlier image again. It reports
// false when the file changed in a way that must not be overwritten.
func (s *Service) revertFile(ctx context.Context, r *run, st *step) (bool, error) {
	data, hash, err := s.cfg.Stacks.Raw(ctx, r.stack)
	if err != nil {
		return false, err
	}
	if st.prevImage == "" {
		s.forget(r.entry.ComposePath)
		config, err := s.resolve(ctx, r.entry.ComposePath, data)
		if err != nil {
			return false, err
		}
		want, _ := parseRef(st.ref)
		have, _ := parseRef(config.Services[st.service].Image)
		return want == have, nil
	}
	file, err := composefile.Parse(data)
	if err != nil {
		return false, nil //nolint:nilerr // edited since the update: never overwritten
	}
	current, err := file.Service(st.service)
	if err != nil {
		return false, nil //nolint:nilerr // edited since the update: never overwritten
	}
	switch current.Config.Image {
	case st.prevImage:
		return true, nil
	case st.newImage:
		if _, err := s.writeImage(ctx, r.stack, st.service, st.prevImage, hash); err != nil {
			r.log(st.service, "could not revert the compose file: %v", err)
			return false, nil
		}
		r.log(st.service, "set image: %s", st.prevImage)
		return true, nil
	}
	return false, nil
}

// pullByDigest pulls ref through compose, so the host's registry logins and
// credential helpers apply.
func (s *Service) pullByDigest(ctx context.Context, r *run, service, ref string) error {
	override, err := writeOverride(service, ref, "missing")
	if err != nil {
		return err
	}
	defer os.Remove(override)
	return s.cfg.Compose.Run(ctx, r.entry.ComposePath, []string{"-f", override, "pull", "--", service}, prefixed(r.out, service))
}
