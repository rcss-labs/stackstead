// Package regclient reads image metadata from container registries: reference
// parsing, version tags, a small registry API client and Docker credentials.
package regclient

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	hubRegistry = "docker.io"
	hubAPIHost  = "registry-1.docker.io"
	maxNameLen  = 255
)

var (
	domainPattern = regexp.MustCompile(`^(?:\[[0-9a-fA-F:.]+\]|[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)*)(?::[0-9]{1,5})?$`)
	repoPattern   = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	tagPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	imageID       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	digestPattern = regexp.MustCompile(`^(?:sha256:[a-f0-9]{64}|sha512:[a-f0-9]{128})$`)
)

// Reference is a normalized image reference.
type Reference struct {
	Registry   string // "docker.io", "ghcr.io", "registry.example.com:5000"
	Repository string // "library/nginx", "linuxserver/jellyfin"
	Tag        string // "latest" when omitted; "" for a digest-only reference
	Digest     string // "sha256:…" when pinned, else ""
}

// ParseReference normalizes s by Docker's rules.
func ParseReference(s string) (Reference, error) {
	invalid := func() (Reference, error) {
		return Reference{}, fmt.Errorf("invalid image reference %q", s)
	}
	if imageID.MatchString(s) {
		return invalid()
	}
	name, digest, pinned := strings.Cut(s, "@")
	if pinned && !digestPattern.MatchString(digest) {
		return invalid()
	}
	tag := ""
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name, tag = name[:i], name[i+1:]
		if !tagPattern.MatchString(tag) {
			return invalid()
		}
	} else if !pinned {
		tag = "latest"
	}

	registry, repository := hubRegistry, name
	if first, rest, found := strings.Cut(name, "/"); found && (strings.ContainsAny(first, ".:") || first == "localhost" || first != strings.ToLower(first)) {
		registry, repository = first, rest
	}
	if registry == "index.docker.io" {
		registry = hubRegistry
	}
	if !domainPattern.MatchString(registry) || len(registry)+len(repository) > maxNameLen || !repoPattern.MatchString(repository) {
		return invalid()
	}
	if registry == hubRegistry && !strings.Contains(repository, "/") {
		repository = "library/" + repository
	}
	return Reference{Registry: registry, Repository: repository, Tag: tag, Digest: digest}, nil
}

// String returns the normalized reference, e.g. "docker.io/library/nginx:1.27".
func (r Reference) String() string {
	s := r.Registry + "/" + r.Repository
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// APIHost is the host that serves the registry API for r.
func (r Reference) APIHost() string {
	if r.Registry == hubRegistry {
		return hubAPIHost
	}
	return r.Registry
}
