package imageupdate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/regclient"
)

const (
	freshFor    = 5 * time.Minute
	unusedAfter = 7 * 24 * time.Hour
)

type group struct {
	ref     regclient.Reference
	digests [][]string // local repository digests of each user that has an image
}

type tagList struct {
	tags      []string
	truncated bool
	err       error
}

// CheckNow starts a check of one stack ("" = all), or joins the running one.
// A running check that does not cover the request is followed by another. It
// reports whether it started one.
func (s *Service) CheckNow(stack string) bool {
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return false
	}
	if s.running {
		if s.scope != "" && s.scope != stack {
			next := stack
			if s.pending != nil && *s.pending != stack {
				next = ""
			}
			s.pending = &next
		}
		s.mu.Unlock()
		return false
	}
	s.running, s.scope = true, stack
	s.checks.Add(1)
	s.mu.Unlock()
	s.publish()
	go s.checkLoop(stack)
	return true
}

func (s *Service) checkLoop(scope string) {
	defer s.checks.Done()
	for {
		s.runCheck(s.ctx, scope)
		s.mu.Lock()
		if s.pending == nil || s.ctx.Err() != nil {
			s.running, s.pending = false, nil
			s.mu.Unlock()
			s.publish()
			return
		}
		scope, s.scope, s.pending = *s.pending, *s.pending, nil
		s.mu.Unlock()
	}
}

// Checking reports whether a check is running.
func (s *Service) Checking() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// runCheck asks the registries about every image the stacks in scope use, once
// per reference. One failure never stops the others.
func (s *Service) runCheck(ctx context.Context, scope string) {
	entries, err := s.cfg.Entries.List(ctx)
	if err != nil {
		s.cfg.Log.Warn("image check: list stacks", "err", err)
		return
	}
	containers, engineErr := s.cfg.Engine.Containers(ctx)
	platform := s.platform(ctx)
	groups := map[string]*group{}
	for _, e := range entries {
		if scope != "" && e.Name != scope {
			continue
		}
		info, err := s.loadFresh(ctx, e)
		if err != nil {
			s.cfg.Log.Warn("image check: read stack", "stack", e.Name, "err", err)
			continue
		}
		for _, svc := range info.services {
			policy, err := s.cfg.Store.Policy(ctx, e.Name, svc.name)
			if err != nil {
				s.cfg.Log.Warn("image check: read policy", "stack", e.Name, "err", err)
				return
			}
			local := s.local(ctx, containers, engineErr, info.project, svc)
			if staticStatus(policy.Policy, svc, local) != "" {
				continue
			}
			key := svc.ref.String()
			g := groups[key]
			if g == nil {
				g = &group{ref: svc.ref}
				groups[key] = g
			}
			if local.deployed() && local.hasImage {
				g.digests = append(g.digests, local.digests)
			}
		}
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	tags := map[string]tagList{}
	for _, key := range keys {
		if ctx.Err() != nil {
			return
		}
		if err := s.checkGroup(ctx, groups[key], platform, tags); err != nil {
			s.cfg.Log.Warn("image check: store result", "image", key, "err", err)
		}
	}
	if scope != "" || ctx.Err() != nil {
		return
	}
	now := s.cfg.Now()
	if err := s.cfg.Store.SetLastRun(ctx, now); err != nil {
		s.cfg.Log.Warn("image check: record run", "err", err)
	}
	if err := s.cfg.Store.PruneChecks(ctx, now.Add(-unusedAfter)); err != nil {
		s.cfg.Log.Warn("image check: prune", "err", err)
	}
}

func parsePlatform(p string) regclient.Platform {
	parts := strings.Split(p, "/")
	out := regclient.Platform{OS: parts[0]}
	if len(parts) > 1 {
		out.Architecture = parts[1]
	}
	if len(parts) > 2 {
		out.Variant = parts[2]
	}
	return out
}

// classify turns a registry failure into the kind and message shown.
func classify(ref regclient.Reference, err error) (kind, msg string) {
	var re *regclient.Error
	if !errors.As(err, &re) {
		return string(regclient.KindNetwork), "the registry could not be reached"
	}
	if re.Kind == regclient.KindAuth {
		return string(re.Kind), re.Msg + "; log in as the stackstead user: sudo -u stackstead -H docker login " + ref.Registry
	}
	return string(re.Kind), re.Msg
}

// checkGroup refreshes the stored check of one reference. A failed request
// keeps what an earlier check found.
func (s *Service) checkGroup(ctx context.Context, g *group, platform string, tags map[string]tagList) error {
	name := g.ref.String()
	now := s.cfg.Now()
	old, found, err := s.cfg.Store.Check(ctx, name, platform)
	if err != nil {
		return err
	}
	if found && old.ErrorKind == "" && now.Sub(old.CheckedAt) < freshFor {
		return nil
	}
	fail := func(err error) error {
		if ctx.Err() != nil {
			return nil //nolint:nilerr // a cancelled check is not the registry's failure
		}
		kind, msg := classify(g.ref, err)
		return s.cfg.Store.SaveCheckError(ctx, name, platform, kind, msg, now)
	}
	digest, err := s.cfg.Registry.HeadDigest(ctx, g.ref)
	if err != nil {
		return fail(err)
	}
	next := Check{Ref: name, Platform: platform, CheckedAt: now, RemoteDigest: digest, Newer: old.Newer, Details: old.Details}
	if next.Details.For != digest {
		next.Details = CheckDetails{Tags: next.Details.Tags}
	}
	// The platform manifest is needed when a local image does not carry the
	// index digest, and its labels describe what is available.
	mismatch := slices.ContainsFunc(g.digests, func(local []string) bool { return !slices.Contains(local, digest) })
	if mismatch && next.Details.For != digest {
		manifest, details, err := s.fetchDetails(ctx, g.ref, platform)
		if err != nil {
			next.ErrorKind, next.Error = classify(g.ref, err)
		} else {
			next.Details.For, next.Details.Remote = digest, details
			next.Details.PlatformDigest, next.Details.ConfigDigest = manifest.PlatformDigest, manifest.ConfigDigest
		}
	}
	if current, ok := regclient.ParseVersionTag(g.ref.Tag); ok {
		repo := g.ref.Registry + "/" + g.ref.Repository
		list, done := tags[repo]
		if !done {
			list.tags, list.truncated, list.err = s.cfg.Registry.Tags(ctx, g.ref)
			tags[repo] = list
		}
		if list.err != nil {
			next.ErrorKind, next.Error = classify(g.ref, list.err)
		} else {
			newer := regclient.NewerTags(current, list.tags)
			next.Newer = NewerTags{Patch: newer.Patch, Minor: newer.Minor, Major: newer.Major, Truncated: list.truncated}
		}
	}
	if ctx.Err() != nil {
		return nil //nolint:nilerr // a cancelled check records nothing
	}
	return s.cfg.Store.SaveCheck(ctx, next)
}

// fetchDetails reads the platform manifest of ref and its image labels.
func (s *Service) fetchDetails(ctx context.Context, ref regclient.Reference, platform string) (regclient.Manifest, ImageDetails, error) {
	manifest, err := s.cfg.Registry.Manifest(ctx, ref, parsePlatform(platform))
	if err != nil {
		return manifest, ImageDetails{}, err
	}
	config, err := s.cfg.Registry.ImageConfig(ctx, ref, manifest.ConfigDigest)
	if err != nil {
		return manifest, ImageDetails{}, err
	}
	return manifest, detailsOf(config.Created, config.Labels), nil
}
