package imageupdate

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/regclient"
)

var ErrUnknownService = errors.New("service not found")

// Refusal is a request the current state does not allow (409).
type Refusal struct{ Msg string }

func (e *Refusal) Error() string { return e.Msg }

// BadRequest is a request that can never be right (400).
type BadRequest struct{ Msg string }

func (e *BadRequest) Error() string { return e.Msg }

// detailsOf reads the OCI labels, falling back to the older label-schema ones.
func detailsOf(created time.Time, labels map[string]string) ImageDetails {
	pick := func(oci, schema string) string {
		if v := labels["org.opencontainers.image."+oci]; v != "" || schema == "" {
			return v
		}
		return labels["org.label-schema."+schema]
	}
	d := ImageDetails{Created: created, Version: pick("version", "version"), Revision: pick("revision", "vcs-ref"),
		Source: pick("source", "vcs-url"), URL: pick("url", "url"), Documentation: pick("documentation", ""), Title: pick("title", "")}
	if d.Created.IsZero() {
		if t, err := time.Parse(time.RFC3339, labels["org.opencontainers.image.created"]); err == nil {
			d.Created = t
		}
	}
	return d
}

// webURL returns s when it may be rendered as a link.
func webURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return s
}

// releaseURL builds the one link to what changed from the source label.
func releaseURL(current, available ImageDetails) string {
	u, err := url.Parse(available.Source)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	path := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if u.Host != "github.com" || strings.Count(path, "/") != 1 {
		return available.Source
	}
	base := "https://github.com/" + path
	switch {
	case available.Version != "":
		return base + "/releases/tag/" + url.PathEscape(available.Version)
	case current.Revision != "" && available.Revision != "":
		return base + "/compare/" + url.PathEscape(current.Revision) + "..." + url.PathEscape(available.Revision)
	}
	return base + "/releases"
}

func side(digest string, d ImageDetails) *apitypes.ImageSide {
	return &apitypes.ImageSide{Digest: digest, Created: d.Created, Version: d.Version, Revision: d.Revision,
		Title: d.Title, URL: webURL(d.URL), Documentation: webURL(d.Documentation)}
}

// matches reports whether the local image is what the check found remotely.
func matches(imageID string, digests []string, c Check) bool {
	return slices.Contains(digests, c.RemoteDigest) ||
		c.Details.For == c.RemoteDigest && c.Details.PlatformDigest != "" &&
			(slices.Contains(digests, c.Details.PlatformDigest) || imageID == c.Details.ConfigDigest)
}

// view is the state every item of one listing is built from.
type view struct {
	platform   string
	containers []engine.Container
	engineErr  error
	rollbacks  map[[2]string]Rollback
}

func (s *Service) newView(ctx context.Context) (view, error) {
	v := view{platform: s.platform(ctx), rollbacks: map[[2]string]Rollback{}}
	v.containers, v.engineErr = s.cfg.Engine.Containers(ctx)
	rows, err := s.cfg.Store.Rollbacks(ctx)
	if err != nil {
		return view{}, err
	}
	for _, r := range rows {
		v.rollbacks[[2]string{r.Stack, r.Service}] = r
	}
	return v, nil
}

// lastItems is the newest outcome of each service; a run that found nothing to
// do does not hide an earlier failure.
func (s *Service) lastItems(ctx context.Context, stack string) (map[string]apitypes.ImageLastRun, error) {
	runs, err := s.cfg.Store.History(ctx, stack, keptRunsPerStack)
	if err != nil {
		return nil, err
	}
	out := map[string]apitypes.ImageLastRun{}
	for _, run := range runs {
		for _, it := range run.Items {
			if _, ok := out[it.Service]; ok || it.Result == ResultUnchanged || it.Result == ResultUpdating {
				continue
			}
			at := run.EndedAt
			if at.IsZero() {
				at = run.StartedAt
			}
			out[it.Service] = apitypes.ImageLastRun{Result: it.Result, At: at, OpID: run.OpID}
		}
	}
	return out, nil
}

func (s *Service) item(ctx context.Context, v view, info stackInfo, svc svcInfo) (apitypes.ImageUpdate, error) {
	stack := info.entry.Name
	policy, err := s.cfg.Store.Policy(ctx, stack, svc.name)
	if err != nil {
		return apitypes.ImageUpdate{}, err
	}
	l := s.local(ctx, v.containers, v.engineErr, info.project, svc)
	out := apitypes.ImageUpdate{Stack: stack, Service: svc.name, Image: svc.image, Policy: policy.Policy,
		TagEditable: svc.editable,
		Skipped:     apitypes.ImageSkip{Digest: policy.SkipDigest, Tag: policy.SkipTag}}
	if svc.image != "" && svc.refErr == nil {
		out.Image = svc.ref.String()
	}
	var currentDetails ImageDetails
	// A healthcheck the compose file declares is known without a container.
	if svc.healthy {
		out.HasHealthcheck = &svc.healthy
	}
	if l.deployed() {
		var longest time.Duration
		for i, c := range l.containers {
			in, err := s.cfg.Engine.InspectContainer(ctx, c.ID)
			if err != nil {
				continue
			}
			has := in.Healthcheck != nil || i > 0 && out.HasHealthcheck != nil && *out.HasHealthcheck
			out.HasHealthcheck = &has
			if in.Healthcheck != nil {
				longest = max(longest, gateTimeout(in.Healthcheck))
			}
		}
		if longest > 0 {
			seconds := int(longest / time.Second)
			out.HealthTimeoutSeconds = &seconds
		}
	}
	if l.deployed() && l.hasImage {
		currentDetails = detailsOf(l.image.Created, l.image.Labels)
		digest := ""
		if len(l.digests) > 0 {
			digest = l.digests[0]
		}
		out.Current = side(digest, currentDetails)
	}
	if r, ok := v.rollbacks[[2]string{stack, svc.name}]; ok {
		created := r.CreatedAt
		out.Rollback = apitypes.ImageRollback{Digest: r.RepoDigest, CreatedAt: &created,
			// A service left without a container by a failed update needs it too.
			Available: l.known && (!l.deployed() || r.halfWritten(svc)) || slices.ContainsFunc(l.containers, func(c engine.Container) bool { return c.ImageID != r.ImageID })}
	}
	static := staticStatus(policy.Policy, svc, l)
	if static != "" {
		out.Status = static
		if static == "error" {
			out.ErrorKind, out.Error = string(regclient.KindProtocol), "the image reference could not be read"
		}
		return out, nil
	}
	check, found, err := s.cfg.Store.Check(ctx, svc.ref.String(), v.platform)
	if err != nil {
		return apitypes.ImageUpdate{}, err
	}
	if !found {
		out.Status = "unchecked"
		if l.known && !l.deployed() {
			out.Status = "not_deployed"
		}
		return out, nil
	}
	checkedAt := check.CheckedAt
	out.CheckedAt, out.ErrorKind, out.Error = &checkedAt, check.ErrorKind, check.Error
	out.NewerTags = apitypes.ImageNewerTags{Patch: check.Newer.Patch, Minor: check.Newer.Minor, Major: check.Newer.Major}
	out.NewerTagsTruncated = check.Newer.Truncated
	switch {
	case check.RemoteDigest == "":
		out.Status = "error"
	case l.known && !l.deployed():
		out.Status = "not_deployed"
	case !l.known || !l.hasImage:
		out.Status = "unchecked"
	case matches(l.image.ID, l.digests, check):
		out.Status = "up_to_date"
		if onlySkipped(out.NewerTags, policy.SkipTag) {
			out.Status = "skipped"
		}
	case policy.SkipDigest == check.RemoteDigest:
		out.Status = "skipped"
	default:
		out.Status = "update_available"
		var remote ImageDetails
		if check.Details.For == check.RemoteDigest {
			remote = check.Details.Remote
		}
		out.Available = side(check.RemoteDigest, remote)
		out.ReleaseURL = releaseURL(currentDetails, remote)
	}
	return out, nil
}

func onlySkipped(t apitypes.ImageNewerTags, skip string) bool {
	found := false
	for _, tag := range []string{t.Patch, t.Minor, t.Major} {
		if tag == "" {
			continue
		}
		if tag != skip {
			return false
		}
		found = true
	}
	return found
}

// List describes every service of the registered stacks, or of one, from the
// stored checks and the live host. It never calls a registry. A stack whose
// file cannot be read is left out.
func (s *Service) List(ctx context.Context, stack string) ([]apitypes.ImageUpdate, error) {
	entries, err := s.cfg.Entries.List(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.newView(ctx)
	if err != nil {
		return nil, err
	}
	out := []apitypes.ImageUpdate{}
	for _, e := range entries {
		if stack != "" && e.Name != stack {
			continue
		}
		info, err := s.loadStack(ctx, e)
		if err != nil {
			s.cfg.Log.Debug("image updates: read stack", "stack", e.Name, "err", err)
			continue
		}
		last, err := s.lastItems(ctx, e.Name)
		if err != nil {
			return nil, err
		}
		for _, svc := range info.services {
			it, err := s.item(ctx, v, info, svc)
			if err != nil {
				return nil, err
			}
			if run, ok := last[svc.name]; ok {
				it.LastRun = &run
			}
			out = append(out, it)
		}
	}
	return out, nil
}

// find loads a stack and one of its services.
func (s *Service) find(ctx context.Context, stack, service string) (stackInfo, svcInfo, error) {
	e, err := s.cfg.Entries.Get(ctx, stack)
	if err != nil {
		return stackInfo{}, svcInfo{}, err
	}
	info, err := s.loadStack(ctx, e)
	if err != nil {
		return stackInfo{}, svcInfo{}, err
	}
	svc, ok := info.service(service)
	if !ok {
		return stackInfo{}, svcInfo{}, ErrUnknownService
	}
	return info, svc, nil
}

// Item describes one service.
func (s *Service) Item(ctx context.Context, stack, service string) (apitypes.ImageUpdate, error) {
	info, svc, err := s.find(ctx, stack, service)
	if err != nil {
		return apitypes.ImageUpdate{}, err
	}
	v, err := s.newView(ctx)
	if err != nil {
		return apitypes.ImageUpdate{}, err
	}
	it, err := s.item(ctx, v, info, svc)
	if err != nil {
		return it, err
	}
	last, err := s.lastItems(ctx, stack)
	if run, ok := last[service]; ok {
		it.LastRun = &run
	}
	return it, err
}

// History is the stack's newest runs.
func (s *Service) History(ctx context.Context, stack string) ([]apitypes.ImageUpdateRun, error) {
	if _, err := s.cfg.Entries.Get(ctx, stack); err != nil {
		return nil, err
	}
	runs, err := s.cfg.Store.History(ctx, stack, 20)
	if err != nil {
		return nil, err
	}
	out := []apitypes.ImageUpdateRun{}
	for _, r := range runs {
		run := apitypes.ImageUpdateRun{OpID: r.OpID, Action: r.Action, StartedAt: r.StartedAt, Result: r.Result,
			AutoRollback: r.AutoRollback, Items: []apitypes.ImageUpdateItem{}}
		if !r.EndedAt.IsZero() {
			run.EndedAt = &r.EndedAt
		}
		for _, it := range r.Items {
			run.Items = append(run.Items, apitypes.ImageUpdateItem{Service: it.Service, FromRef: it.FromRef, FromDigest: it.FromDigest,
				ToRef: it.ToRef, ToDigest: it.ToDigest, Result: it.Result, Message: it.Message})
		}
		out = append(out, run)
	}
	return out, nil
}

// SetPolicy changes a service's policy.
func (s *Service) SetPolicy(ctx context.Context, stack, service, policy string) (apitypes.ImageUpdate, error) {
	if policy != PolicyOff && policy != PolicyNotify && policy != PolicyManual {
		return apitypes.ImageUpdate{}, &BadRequest{"policy must be off, notify or manual"}
	}
	if _, _, err := s.find(ctx, stack, service); err != nil {
		return apitypes.ImageUpdate{}, err
	}
	if err := s.cfg.Store.SetPolicy(ctx, stack, service, policy); err != nil {
		return apitypes.ImageUpdate{}, err
	}
	s.publish()
	return s.Item(ctx, stack, service)
}

// SetSkip hides the digest and/or tag that is available now.
func (s *Service) SetSkip(ctx context.Context, stack, service, digest, tag string) (apitypes.ImageUpdate, error) {
	it, err := s.Item(ctx, stack, service)
	if err != nil {
		return it, err
	}
	switch {
	case digest == "" && tag == "":
		return it, &BadRequest{"give the digest or tag to skip"}
	case digest != "" && (it.Available == nil || it.Available.Digest != digest) && digest != it.Skipped.Digest:
		return it, &BadRequest{"that digest is not the one available"}
	case tag != "" && tag != it.NewerTags.Patch && tag != it.NewerTags.Minor && tag != it.NewerTags.Major:
		return it, &BadRequest{"that tag is not one of the newer tags"}
	}
	if err := s.cfg.Store.SetSkip(ctx, stack, service, digest, tag); err != nil {
		return it, err
	}
	s.publish()
	return s.Item(ctx, stack, service)
}

// ClearSkip shows skipped versions again.
func (s *Service) ClearSkip(ctx context.Context, stack, service string) (apitypes.ImageUpdate, error) {
	if _, _, err := s.find(ctx, stack, service); err != nil {
		return apitypes.ImageUpdate{}, err
	}
	if err := s.cfg.Store.SetSkip(ctx, stack, service, "", ""); err != nil {
		return apitypes.ImageUpdate{}, err
	}
	s.publish()
	return s.Item(ctx, stack, service)
}

// Changes describes the build an update would bring: of a newer tag, whose
// details are fetched when first asked for, or with no tag the newer build of
// the same one.
func (s *Service) Changes(ctx context.Context, stack, service, tag string) (apitypes.ImageChanges, error) {
	var out apitypes.ImageChanges
	it, err := s.Item(ctx, stack, service)
	if err != nil {
		return out, err
	}
	if tag == "" {
		if it.Available == nil {
			return out, &Refusal{"there is no newer build of this tag"}
		}
		return apitypes.ImageChanges{ImageSide: *it.Available, ReleaseURL: it.ReleaseURL}, nil
	}
	if tag != it.NewerTags.Patch && tag != it.NewerTags.Minor && tag != it.NewerTags.Major {
		return out, &BadRequest{"that tag is not one of the newer tags"}
	}
	_, svc, err := s.find(ctx, stack, service)
	if err != nil {
		return out, err
	}
	check, _, err := s.cfg.Store.Check(ctx, svc.ref.String(), s.platform(ctx))
	if err != nil {
		return out, err
	}
	details, ok := check.Details.Tags[tag]
	if !ok {
		ref := svc.ref
		ref.Tag = tag
		var manifest regclient.Manifest
		manifest, details, err = s.fetchDetails(ctx, ref, check.Platform)
		if err != nil {
			_, msg := classify(ref, err)
			return out, &Refusal{msg}
		}
		if check.Details.Tags == nil {
			check.Details.Tags = map[string]ImageDetails{}
		}
		details.Digest = manifest.Digest
		check.Details.Tags[tag] = details
		if err := s.cfg.Store.SaveCheck(ctx, check); err != nil {
			return out, err
		}
	}
	var current ImageDetails
	if it.Current != nil {
		current = ImageDetails{Revision: it.Current.Revision}
	}
	return apitypes.ImageChanges{ImageSide: *side(details.Digest, details), ReleaseURL: releaseURL(current, details)}, nil
}
