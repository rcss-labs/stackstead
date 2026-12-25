package imageupdate

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/composefile"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

// Operation actions.
const (
	ActionUpdate   = "update"
	ActionRollback = "rollback"
)

const (
	rollbackTag = "previous"
	// stepTimeout bounds the steps that must not be cancelled half way: the
	// recreate, and everything a rollback does for one service.
	stepTimeout = 5 * time.Minute
	// serviceTimeout is the share of the operation timeout each service needs.
	serviceTimeout = 10 * time.Minute
)

// Request asks for an update. No services means every service with an update
// available and policy manual. Hash is required when a tag changes.
type Request struct {
	Stack        string
	Services     []Target
	AutoRollback bool
	Hash         string
}

// Target is one service; Tag "" keeps the tag and takes its newer build.
type Target struct{ Service, Tag string }

var composeVersionPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.\d+`)

// checkComposeVersion needs v2.8.0, the first with `up --pull`: without
// `--pull never` a rollback could pull the bad image again.
func checkComposeVersion(version string) error {
	if m := composeVersionPattern.FindStringSubmatch(version); m != nil {
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		if major > 2 || major == 2 && minor >= 8 {
			return nil
		}
	}
	return &Refusal{fmt.Sprintf("Image updates need Docker Compose v2.8.0 or newer (found %s)", version)}
}

var repoComponent = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)

var unsafeInRepo = regexp.MustCompile(`[^a-z0-9]+`)

func repoPart(name string) string {
	if repoComponent.MatchString(name) {
		return name
	}
	// The hash keeps "Web" and "web" apart.
	sum := sha256.Sum256([]byte(name))
	clean := strings.Trim(unsafeInRepo.ReplaceAllString(strings.ToLower(name), "-"), "-")
	return strings.TrimPrefix(fmt.Sprintf("%s-%x", clean, sum[:4]), "-")
}

// rollbackRepo names the repository of a service's rollback tag.
func rollbackRepo(project, service string) string {
	return "stackstead-rollback/" + repoPart(project) + "/" + repoPart(service)
}

// splitImage separates an image reference as written into repository and tag.
func splitImage(ref string) (repo, tag string) {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i], ref[i+1:]
	}
	return ref, "latest"
}

// target is one validated step of an update.
type target struct {
	svc      svcInfo
	newImage string // the literal image: to write; "" keeps the file
}

type plan struct {
	info    stackInfo
	targets []target
}

// preflight refuses what lifecycle actions refuse, plus an old compose.
func (s *Service) preflight(ctx context.Context, stack string) (stackInfo, error) {
	entry, err := s.cfg.Stacks.Lifecycle(ctx, stack)
	if err != nil {
		return stackInfo{}, err
	}
	version, err := s.cfg.Compose.Version(ctx)
	if err != nil {
		return stackInfo{}, err
	}
	if err := checkComposeVersion(version); err != nil {
		return stackInfo{}, err
	}
	return s.loadFresh(ctx, entry)
}

// plan validates a request and orders it by depends_on.
func (s *Service) plan(ctx context.Context, req Request) (plan, error) {
	info, err := s.preflight(ctx, req.Stack)
	if err != nil {
		return plan{}, err
	}
	v, err := s.newView(ctx)
	if err != nil {
		return plan{}, err
	}
	if v.engineErr != nil {
		return plan{}, v.engineErr
	}
	wanted := req.Services
	if len(wanted) == 0 {
		for _, svc := range info.services {
			it, err := s.item(ctx, v, info, svc)
			if err != nil {
				return plan{}, err
			}
			if it.Status == "update_available" && it.Policy == PolicyManual {
				wanted = append(wanted, Target{Service: svc.name})
			}
		}
		if len(wanted) == 0 {
			return plan{}, &Refusal{"no service of this stack has an update to apply"}
		}
	}
	chosen := map[string]target{}
	for _, w := range wanted {
		svc, ok := info.service(w.Service)
		if !ok {
			return plan{}, fmt.Errorf("%w: %s", ErrUnknownService, w.Service)
		}
		if _, dup := chosen[w.Service]; dup {
			return plan{}, &BadRequest{"service " + w.Service + " is named twice"}
		}
		t := target{svc: svc}
		it, err := s.item(ctx, v, info, svc)
		if err != nil {
			return plan{}, err
		}
		local := s.local(ctx, v.containers, nil, info.project, svc)
		switch {
		case it.Policy != PolicyManual:
			return plan{}, &Refusal{fmt.Sprintf("%s: policy is %s: change it to manual to update here", svc.name, it.Policy)}
		case it.Status == "pinned" || it.Status == "build_only" || it.Status == "local_only" || it.Status == "library" || it.Status == "error" && svc.refErr != nil:
			return plan{}, &Refusal{fmt.Sprintf("%s cannot be updated here (%s)", svc.name, it.Status)}
		case !local.deployed() || !local.hasImage:
			return plan{}, &Refusal{svc.name + " has no container yet: use Up"}
		}
		if w.Tag != "" {
			switch {
			case w.Tag != it.NewerTags.Patch && w.Tag != it.NewerTags.Minor && w.Tag != it.NewerTags.Major:
				return plan{}, &BadRequest{fmt.Sprintf("%s: %s is not one of the newer tags", svc.name, w.Tag)}
			case !svc.editable:
				return plan{}, &BadRequest{svc.name + ": the image is set through a variable or cannot be edited here; change it in the Compose tab or .env"}
			case req.Hash == "":
				return plan{}, &BadRequest{"hash is required to change a tag"}
			case req.Hash != info.hash:
				return plan{}, composefile.ErrConflict
			}
			repo, _ := splitImage(svc.literal)
			t.newImage = repo + ":" + w.Tag
		}
		chosen[w.Service] = t
	}
	order, err := dependencyOrder(info.services)
	if err != nil {
		return plan{}, err
	}
	p := plan{info: info}
	for _, name := range order {
		if t, ok := chosen[name]; ok {
			p.targets = append(p.targets, t)
		}
	}
	return p, nil
}

// dependencyOrder sorts services so dependencies come first, ties by name.
func dependencyOrder(services []svcInfo) ([]string, error) {
	deps := map[string][]string{}
	for _, svc := range services {
		deps[svc.name] = svc.dependsOn
	}
	var out []string
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(string) error
	visit = func(name string) error {
		switch state[name] {
		case 1:
			return &BadRequest{"depends_on has a cycle at " + name}
		case 2:
			return nil
		}
		state[name] = 1
		for _, dep := range deps[name] {
			if _, ok := deps[dep]; ok {
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		state[name] = 2
		out = append(out, name)
		return nil
	}
	for _, svc := range services { // already sorted by name
		if err := visit(svc.name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Preview returns the compose file a request's tag changes would write, and
// the hash it was computed from.
func (s *Service) Preview(ctx context.Context, req Request) ([]byte, string, error) {
	p, err := s.plan(ctx, req)
	if err != nil {
		return nil, "", err
	}
	data, hash, err := s.cfg.Stacks.Raw(ctx, req.Stack)
	if err != nil {
		return nil, "", err
	}
	if req.Hash != "" && hash != req.Hash {
		return nil, "", composefile.ErrConflict
	}
	file, err := composefile.Parse(data)
	if err != nil {
		return nil, "", err
	}
	changed := false
	for _, t := range p.targets {
		if t.newImage == "" {
			continue
		}
		current, err := file.Service(t.svc.name)
		if err != nil {
			return nil, "", err
		}
		current.Config.Image = t.newImage
		if file, err = file.UpdateService(t.svc.name, current.Config); err != nil {
			return nil, "", err
		}
		changed = true
	}
	if !changed {
		return nil, "", &BadRequest{"no tag changes to preview"}
	}
	return file.Bytes(), hash, nil
}

// startRun starts fn as an operation; fn learns the operation's id.
func (s *Service) startRun(stack, action, service string, services int, fn func(ctx context.Context, opID string, out func(string)) error) (stacks.Operation, error) {
	timeout := s.cfg.Ops.Timeout()
	if timeout > 0 {
		timeout = max(timeout, time.Duration(services)*serviceTimeout)
	}
	ready := make(chan string, 1)
	op, err := s.cfg.Ops.StartServiceTimeout(stack, action, service, timeout, func(ctx context.Context, out func(string)) error {
		defer s.refresh(ctx)
		return fn(ctx, <-ready, out)
	})
	if err != nil {
		return stacks.Operation{}, err
	}
	ready <- op.ID
	return op, nil
}

// refreshTimeout bounds how long the end of a run waits for the container state.
const refreshTimeout = 3 * time.Second

func (s *Service) refresh(ctx context.Context) {
	if s.cfg.Refresh == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	if err := s.cfg.Refresh(rctx); err != nil {
		s.cfg.Log.Warn("could not refresh the container state after an image update", "err", err)
	}
}

// Start validates req and runs the update as an operation.
func (s *Service) Start(ctx context.Context, req Request) (stacks.Operation, error) {
	p, err := s.plan(ctx, req)
	if err != nil {
		return stacks.Operation{}, err
	}
	service := ""
	if len(req.Services) == 1 {
		service = req.Services[0].Service
	}
	return s.startRun(req.Stack, ActionUpdate, service, len(p.targets), func(ctx context.Context, opID string, out func(string)) error {
		return s.runUpdate(ctx, opID, p, req, out)
	})
}

// step is what it takes to put one service back.
type step struct {
	service   string
	imageID   string // image to go back to
	digest    string // its repository digest, to pull it again if it is gone
	ref       string // reference imageID belongs to
	prevImage string // image: text to restore; "" unless the tag changed
	newImage  string // image: text the update wrote
	replicas  int
	job       bool // it had ended when the run began, so it may end again

	// What abort undoes. It differs from the above when an earlier image is
	// kept because the last update failed.
	fileBefore string // image: text this step replaced; "" if it wrote nothing
	pullRef    string // reference this step pulls
	tagBefore  string // image pullRef pointed at before the pull
	item       Item
}

// run is one update in progress.
type run struct {
	id      int64
	stack   string
	entry   stacks.Entry
	project string
	peers   []svcInfo // every service of the stack
	out     func(string)
	steps   []*step // the services this run recreated or is recreating
}

func (r *run) log(service, format string, args ...any) {
	r.out("[" + service + "] " + fmt.Sprintf(format, args...))
}

func prefixed(out func(string), service string) func(string) {
	return func(line string) { out("[" + service + "] " + line) }
}

func (s *Service) runUpdate(ctx context.Context, opID string, p plan, req Request, out func(string)) error {
	// The records must survive cancellation and shutdown.
	record := context.WithoutCancel(ctx)
	id, err := s.cfg.Store.StartRun(record, opID, req.Stack, ActionUpdate, req.AutoRollback, s.cfg.Now())
	if err != nil {
		return err
	}
	r := &run{id: id, stack: req.Stack, entry: p.info.entry, project: p.info.project, peers: p.info.services, out: out}
	hash := req.Hash
	var failure error
	for _, t := range p.targets {
		if ctx.Err() != nil {
			failure = fmt.Errorf("stopped before %s", t.svc.name)
			break
		}
		st, recreated, err := s.updateService(ctx, r, t, &hash)
		if err == nil {
			continue
		}
		failure = fmt.Errorf("%s: %w", t.svc.name, err)
		r.log(t.svc.name, "failed: %v", err)
		if st != nil && !recreated {
			// Nothing was recreated: only the tag, the file and the rollback record moved.
			st.item.Result, st.item.Message = ResultFailed, err.Error()
			s.save(record, r, st)
		} else if st != nil {
			st.item.Result, st.item.Message = ResultFailed, err.Error()
			r.steps = append(r.steps, st)
			s.save(record, r, st)
		}
		break
	}
	if failure != nil {
		failure = s.afterFailure(record, r, req.AutoRollback, failure)
	}
	result := "succeeded"
	if failure != nil {
		result = "failed"
	}
	if err := s.cfg.Store.FinishRun(record, id, result, s.cfg.Now()); err != nil {
		s.cfg.Log.Warn("record update run", "err", err)
	}
	return failure
}

// afterFailure rolls back every recreated service, newest first, or says that
// it can be done.
func (s *Service) afterFailure(ctx context.Context, r *run, auto bool, failure error) error {
	if !auto {
		if len(r.steps) > 0 {
			return fmt.Errorf("%w; rollback available", failure)
		}
		return failure
	}
	done := 0
	var failed []string
	for _, st := range slices.Backward(r.steps) {
		if err := s.restore(ctx, r, st); err != nil {
			failed = append(failed, fmt.Sprintf("rollback of %s failed: %v", st.service, err))
			continue
		}
		done++
	}
	msg := failure.Error()
	if done == 1 {
		msg += "; rolled back 1 service"
	} else if done > 1 {
		msg += fmt.Sprintf("; rolled back %d services", done)
	}
	if len(failed) > 0 {
		msg += "; " + strings.Join(failed, "; ")
	}
	return errors.New(msg)
}

func (s *Service) save(ctx context.Context, r *run, st *step) {
	if err := s.cfg.Store.SaveItem(ctx, r.id, &st.item); err != nil {
		s.cfg.Log.Warn("record update item", "stack", r.stack, "service", st.service, "err", err)
	}
}

// keepRollback reports whether the stored rollback image must not be replaced:
// the service still runs what a failed update left it with, so the stored image
// is the last one known to work. Runs that recreated nothing are looked past.
func (s *Service) keepRollback(ctx context.Context, stack string, old Rollback, current string) (bool, error) {
	if old.ImageID == current {
		return false, nil
	}
	runs, err := s.cfg.Store.History(ctx, stack, keptRunsPerStack)
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		for _, it := range run.Items {
			if it.Service != old.Service {
				continue
			}
			switch {
			case it.Result == ResultUpdated || it.Result == ResultRolledBack:
				return false, nil
			case it.Result != ResultUnchanged && it.ToImage == current:
				return true, nil
			}
		}
	}
	return false, nil
}

// updateService updates one service. recreated reports whether its containers
// may have been touched; a nil step means nothing was changed at all.
func (s *Service) updateService(ctx context.Context, r *run, t target, hash *string) (st *step, recreated bool, err error) {
	record := context.WithoutCancel(ctx)
	name := t.svc.name
	// The file may have been edited since the request was validated.
	info, err := s.loadFresh(ctx, r.entry)
	if err != nil {
		return nil, false, fmt.Errorf("read the compose file: %w", err)
	}
	if now, ok := info.service(name); !ok || now.image != t.svc.image {
		return nil, false, errors.New("the compose file changed since the update was requested")
	}
	containers, err := s.cfg.Engine.Containers(ctx)
	if err != nil {
		return nil, false, err
	}
	local := s.local(ctx, containers, nil, r.project, t.svc)
	if !local.deployed() || !local.hasImage {
		return nil, false, errors.New("the service has no container any more")
	}
	digest := ""
	if len(local.digests) > 0 {
		digest = local.digests[0]
	}

	old, had, err := s.cfg.Store.Rollback(ctx, r.stack, name)
	if err != nil {
		return nil, false, err
	}
	keep := false
	if had {
		if keep, err = s.keepRollback(ctx, r.stack, old, local.image.ID); err != nil {
			return nil, false, err
		}
	}
	row := Rollback{Stack: r.stack, Service: name, ImageID: local.image.ID, RepoDigest: digest, Ref: t.svc.image,
		RollbackRef: rollbackRepo(r.project, name) + ":" + rollbackTag, CreatedAt: s.cfg.Now()}
	_, row.Tag = splitImage(t.svc.image)
	if keep {
		row = old
	}
	if t.newImage != "" {
		// PrevImage must name the image that is kept, which is not always the
		// one the file names now.
		if row.PrevImage == "" {
			row.PrevImage = row.Ref
			if sameRef(t.svc.image, row.Ref) {
				row.PrevImage = t.svc.literal
			}
		}
		row.NewImage = t.newImage
	}
	st = &step{service: name, imageID: row.ImageID, digest: row.RepoDigest, ref: row.Ref,
		prevImage: row.PrevImage, newImage: row.NewImage, replicas: len(local.containers),
		job: s.ended(ctx, local.containers, false)}
	if keep {
		r.log(name, "keeping the earlier rollback image: the last update of this service failed")
		if err := s.cfg.Store.SaveRollback(record, row); err != nil {
			return nil, false, err
		}
	} else {
		if err := s.cfg.Engine.TagImage(ctx, row.ImageID, rollbackRepo(r.project, name), rollbackTag); err != nil {
			return nil, false, fmt.Errorf("keep the current image: %w", err)
		}
		if err := s.cfg.Store.SaveRollback(record, row); err != nil {
			return nil, false, err
		}
	}
	// undoRecord puts the previous rollback record back when this step ends up
	// changing no container.
	undoRecord := func() {
		if had {
			if !keep {
				if err := s.cfg.Engine.TagImage(record, old.ImageID, rollbackRepo(r.project, name), rollbackTag); err != nil {
					r.log(name, "could not restore the earlier rollback tag: %v", err)
					return // the row keeps matching the tag
				}
			}
			if err := s.cfg.Store.SaveRollback(record, old); err != nil {
				s.cfg.Log.Warn("restore rollback record", "err", err)
			}
			return
		}
		if _, err := s.cfg.Engine.RemoveImage(record, row.RollbackRef); err != nil && !errors.Is(err, engine.ErrImageNotFound) {
			r.log(name, "could not remove the rollback tag: %v", err)
		}
		if err := s.cfg.Store.DeleteRollback(record, r.stack, name); err != nil {
			s.cfg.Log.Warn("delete rollback record", "err", err)
		}
	}

	newRef := t.svc.image
	if t.newImage != "" {
		repo, _ := splitImage(t.svc.image)
		_, tag := splitImage(t.newImage)
		newRef = repo + ":" + tag
	}
	st.item = Item{Service: name, FromRef: t.svc.image, FromImage: local.image.ID, FromDigest: digest, ToRef: newRef, Result: ResultUpdating}
	s.save(record, r, st)

	if t.newImage != "" {
		written, err := s.writeImage(record, r.stack, name, t.newImage, *hash)
		if err != nil {
			undoRecord()
			return st, false, fmt.Errorf("write the new tag: %w", err)
		}
		*hash = written
		st.fileBefore = t.svc.literal
		r.log(name, "set image: %s", t.newImage)
	}

	unlock, err := s.lockRef(ctx, newRef)
	if err != nil {
		s.abort(record, r, st, hash)
		undoRecord()
		return st, false, err
	}
	defer unlock()
	st.pullRef = newRef
	if before, err := s.cfg.Engine.InspectImage(ctx, newRef); err == nil {
		st.tagBefore = before.ID
	}
	// abandon ends a step that has not recreated anything.
	abandon := func(cause error) (*step, bool, error) {
		s.abort(record, r, st, hash)
		undoRecord()
		return st, false, cause
	}
	if err := s.pull(ctx, r, t.svc); err != nil {
		return abandon(fmt.Errorf("pull: %w", err))
	}
	pulled, err := s.cfg.Engine.InspectImage(ctx, newRef)
	if err != nil {
		return abandon(fmt.Errorf("read the pulled image: %w", err))
	}
	st.item.ToImage = pulled.ID
	if digests := repoDigests(pulled, t.svc.ref); len(digests) > 0 {
		st.item.ToDigest = digests[0]
	}
	// Recorded before the recreate, so a server stopped here knows what it was
	// switching to.
	s.save(record, r, st)
	if t.newImage == "" && !slices.ContainsFunc(local.containers, func(c engine.Container) bool { return c.ImageID != pulled.ID }) {
		undoRecord()
		st.item.Result = ResultUnchanged
		s.save(record, r, st)
		r.log(name, "already runs the newest image")
		return st, false, nil
	}
	if err := ctx.Err(); err != nil {
		return abandon(errors.New("cancelled before the service was recreated"))
	}
	if err := s.recreate(record, r, st, "", prefixed(r.out, name)); err != nil {
		return st, true, fmt.Errorf("recreate: %w", err)
	}
	unlock()
	gate := s.waitHealthy(ctx, r.project, name, pulled.ID, st.replicas, st.job, prefixed(r.out, name))
	if !gate.OK {
		return st, true, errors.New(gate.Reason)
	}
	st.item.Result = ResultUpdated
	s.save(record, r, st)
	r.steps = append(r.steps, st)
	s.noteSharers(record, r, newRef, pulled.ID, name, "the new image")
	return st, true, nil
}

// pull fetches the service's image whatever its pull_policy says: compose
// skips the pull for a policy that the image already on the host satisfies.
func (s *Service) pull(ctx context.Context, r *run, svc svcInfo) error {
	args := []string{"pull", "--", svc.name}
	switch svc.pullPolicy {
	case "missing", "if_not_present", "never", "build":
		override, err := writeOverride(svc.name, "", "always")
		if err != nil {
			return err
		}
		defer os.Remove(override)
		args = append([]string{"-f", override}, args...)
	}
	return s.cfg.Compose.Run(ctx, r.entry.ComposePath, args, prefixed(r.out, svc.name))
}

// writeImage sets the service's image: through the normal hash-checked save and
// returns the new file hash.
func (s *Service) writeImage(ctx context.Context, stack, service, image, hash string) (string, error) {
	data, _, err := s.cfg.Stacks.Raw(ctx, stack)
	if err != nil {
		return "", err
	}
	file, err := composefile.Parse(data)
	if err != nil {
		return "", err
	}
	current, err := file.Service(service)
	if err != nil {
		return "", err
	}
	current.Config.Image = image
	res, err := s.cfg.Stacks.UpdateService(ctx, stack, service, current.Config, hash, nil)
	return res.Hash, err
}

// abort undoes what a step did before recreating anything: the tag written to
// the file and the local tag the pull moved, which other services may use.
func (s *Service) abort(ctx context.Context, r *run, st *step, hash *string) {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	if st.fileBefore != "" {
		written, err := s.writeImage(ctx, r.stack, st.service, st.fileBefore, *hash)
		if err != nil {
			r.log(st.service, "could not restore image: %s in the compose file: %v", st.fileBefore, err)
		} else {
			*hash = written
		}
	}
	if st.tagBefore == "" {
		return
	}
	if now, err := s.cfg.Engine.InspectImage(ctx, st.pullRef); err == nil && now.ID != st.tagBefore {
		repo, tag := splitImage(st.pullRef)
		if err := s.cfg.Engine.TagImage(ctx, st.tagBefore, repo, tag); err != nil {
			r.log(st.service, "could not move %s back: %v", st.pullRef, err)
		}
	}
}

func sameRef(a, b string) bool {
	x, errA := parseRef(a)
	y, errB := parseRef(b)
	return errA == nil && errB == nil && x == y
}

// recreate replaces the service's containers. It never pulls or builds, keeps
// the number of replicas, and finishes even when the operation is cancelled,
// so a service is not left without a container.
func (s *Service) recreate(ctx context.Context, r *run, st *step, override string, out func(string)) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepTimeout)
	defer cancel()
	var args []string
	if override != "" {
		args = append(args, "-f", override)
	}
	args = append(args, "up", "-d", "--no-deps", "--no-build", "--pull", "never")
	if st.replicas > 1 {
		args = append(args, "--scale", st.service+"="+strconv.Itoa(st.replicas))
	}
	if err := s.cfg.Compose.Run(ctx, r.entry.ComposePath, append(args, "--", st.service), out); err != nil {
		return err
	}
	return s.recreateJoined(ctx, r, st.service)
}

// recreateJoined recreates the running services that use a namespace of the
// service just recreated: theirs went away with the old container, and
// --no-deps leaves them there, running without a network.
func (s *Service) recreateJoined(ctx context.Context, r *run, service string) error {
	var containers []engine.Container
	for _, peer := range r.peers {
		if !slices.Contains(peer.joins, service) {
			continue
		}
		if containers == nil {
			var err error
			if containers, err = s.cfg.Engine.Containers(ctx); err != nil {
				return err
			}
		}
		own := slices.DeleteFunc(serviceContainers(containers, r.project, peer.name), func(c engine.Container) bool { return c.State != "running" && c.State != "restarting" })
		if len(own) == 0 {
			continue
		}
		r.log(peer.name, "recreating: it uses a namespace of %s", service)
		if err := s.recreatePeer(ctx, r, peer, own); err != nil {
			return fmt.Errorf("%s, which uses a namespace of %s: %w", peer.name, service, err)
		}
	}
	return nil
}

func (s *Service) recreatePeer(ctx context.Context, r *run, peer svcInfo, own []engine.Container) error {
	args := []string{"up", "-d", "--no-deps", "--no-build", "--pull", "never", "--force-recreate"}
	if len(own) > 1 {
		args = append(args, "--scale", peer.name+"="+strconv.Itoa(len(own)))
	}
	// Its tag may have moved since it was created; this must not update it.
	if img, err := s.cfg.Engine.InspectImage(ctx, peer.image); err != nil || img.ID != own[0].ImageID {
		override, err := writeOverride(peer.name, own[0].ImageID, "missing")
		if err != nil {
			return err
		}
		defer os.Remove(override)
		args = append([]string{"-f", override}, args...)
	}
	return s.cfg.Compose.Run(ctx, r.entry.ComposePath, append(args, "--", peer.name), prefixed(r.out, peer.name))
}

// lockRef serializes moving a tag and creating containers from it, across
// stacks: otherwise one stack's rollback could hand another the wrong image.
func (s *Service) lockRef(ctx context.Context, image string) (func(), error) {
	key := image
	if ref, err := parseRef(image); err == nil {
		key = ref
	}
	s.mu.Lock()
	ch := s.refLocks[key]
	if ch == nil {
		ch = make(chan struct{}, 1)
		s.refLocks[key] = ch
	}
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var released bool
	return func() {
		if !released {
			released = true
			<-ch
		}
	}, nil
}

// noteSharers says which other services run a different build of a tag this
// run moved: their next Up would switch them to it.
func (s *Service) noteSharers(ctx context.Context, r *run, image, imageID, service, what string) string {
	ref, err := parseRef(image)
	if err != nil {
		return ""
	}
	entries, err := s.cfg.Entries.List(ctx)
	if err != nil {
		return ""
	}
	containers, err := s.cfg.Engine.Containers(ctx)
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range entries {
		info, err := s.loadStack(ctx, e)
		if err != nil {
			continue
		}
		for _, svc := range info.services {
			if svc.image == "" || svc.refErr != nil || svc.ref.String() != ref ||
				e.Name == r.stack && (svc.name == service || r.includes(svc.name)) {
				continue
			}
			if slices.ContainsFunc(serviceContainers(containers, info.project, svc.name), func(c engine.Container) bool { return c.ImageID != imageID }) {
				names = append(names, e.Name+"/"+svc.name)
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	note := fmt.Sprintf("%s now points at %s; %s runs a different build of it and would switch on its next Up", image, what, strings.Join(names, ", "))
	r.log(service, "note: %s", note)
	return note
}

func (r *run) includes(service string) bool {
	return slices.ContainsFunc(r.steps, func(st *step) bool { return st.service == service })
}

// writeOverride writes a compose file that changes how one service gets its
// image, without touching the stack's file. An empty image keeps the service's.
func writeOverride(service, image, pullPolicy string) (string, error) {
	f, err := os.CreateTemp("", "stackstead-update-*.yaml")
	if err != nil {
		return "", err
	}
	content := fmt.Sprintf("services:\n  %q:\n    pull_policy: %s\n", service, pullPolicy)
	if image != "" {
		content += fmt.Sprintf("    image: %q\n", image)
	}
	_, werr := f.WriteString(content)
	if err := errors.Join(werr, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
