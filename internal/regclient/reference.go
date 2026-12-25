// Package regclient reads image metadata from container registries: reference
// parsing, version tags, a small registry API client and Docker credentials.
package regclient

// Reference is a normalized image reference.
type Reference struct {
	Registry   string // "docker.io", "ghcr.io", "registry.example.com:5000"
	Repository string // "library/nginx", "linuxserver/jellyfin"
	Tag        string // "latest" when omitted; "" for a digest-only reference
	Digest     string // "sha256:…" when pinned, else ""
}

// ParseReference normalizes s by Docker's rules.
func ParseReference(s string) (Reference, error) { return Reference{}, errNotImplemented }

// String returns the normalized reference, e.g. "docker.io/library/nginx:1.27".
func (r Reference) String() string { return "" }

// APIHost is the host that serves the registry API for r.
func (r Reference) APIHost() string { return "" }
