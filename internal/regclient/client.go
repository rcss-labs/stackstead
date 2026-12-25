package regclient

import (
	"context"
	"net/http"
	"time"
)

// Options configures a Client. The zero value is anonymous, HTTPS-only apart
// from loopback, and uses the environment's proxy.
type Options struct {
	// Credentials may be nil for anonymous access.
	Credentials CredentialStore
	// Insecure reports whether the daemon treats registry (Reference.Registry)
	// as insecure, which allows plain HTTP to it. Loopback is always allowed.
	// It may be called concurrently.
	Insecure func(registry string) bool
	// UserAgent defaults to "stackstead/<version>".
	UserAgent string
	// Transport defaults to a clone of http.DefaultTransport.
	Transport http.RoundTripper
	// Now defaults to time.Now.
	Now func() time.Time
}

// Client reads from registries. It is safe for concurrent use, limits requests
// in flight, and remembers tokens and rate limits between calls.
type Client struct {
	opts Options
}

// NewClient returns a Client.
func NewClient(opts Options) *Client { return &Client{opts: opts} }

// Platform selects an image in a multi-platform index.
type Platform struct {
	OS           string
	Architecture string
	Variant      string
}

// Manifest describes what a reference resolves to for one platform.
type Manifest struct {
	Digest         string // digest of what the tag or digest points at (index or image)
	MediaType      string // media type of that document
	PlatformDigest string // image manifest for the platform; equals Digest for a single image
	ConfigDigest   string // config blob of that image manifest
}

// ImageConfig is the part of an image's config blob that describes a change.
type ImageConfig struct {
	Created time.Time // zero when the image does not say
	Labels  map[string]string
}

// HeadDigest returns the digest ref's tag (or digest) points at.
func (c *Client) HeadDigest(ctx context.Context, ref Reference) (string, error) {
	return "", errNotImplemented
}

// Manifest fetches ref's manifest and resolves it for platform.
func (c *Client) Manifest(ctx context.Context, ref Reference, platform Platform) (Manifest, error) {
	return Manifest{}, errNotImplemented
}

// Tags lists ref's repository tags. truncated is true when the page cap was hit.
func (c *Client) Tags(ctx context.Context, ref Reference) (tags []string, truncated bool, err error) {
	return nil, false, errNotImplemented
}

// ImageConfig fetches the config blob digest (Manifest.ConfigDigest) from
// ref's repository.
func (c *Client) ImageConfig(ctx context.Context, ref Reference, digest string) (ImageConfig, error) {
	return ImageConfig{}, errNotImplemented
}

// RateLimitRemaining returns the last ratelimit-remaining value the registry
// (Reference.Registry) sent, if any.
func (c *Client) RateLimitRemaining(registry string) (int, bool) { return 0, false }
