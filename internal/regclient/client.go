package regclient

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/rcss-labs/stackstead/internal/version"
)

const (
	requestTimeout = 15 * time.Second
	maxInFlight    = 4
	maxPerHost     = 2

	maxManifestBytes = 4 << 20
	maxTagPageBytes  = 1 << 20
	maxConfigBytes   = 1 << 20
	maxTagPages      = 20

	mediaOCIIndex       = "application/vnd.oci.image.index.v1+json"
	mediaDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

var manifestAccept = strings.Join([]string{mediaOCIIndex, mediaDockerList, mediaOCIManifest, mediaDockerManifest}, ", ")

// Options configures a Client. The zero value is anonymous, HTTPS-only apart
// from loopback, and uses the environment's proxy.
type Options struct {
	// Credentials may be nil for anonymous access.
	Credentials CredentialStore
	// Insecure reports whether the daemon treats registry (Reference.Registry)
	// as insecure, which allows plain HTTP and untrusted certificates for it.
	// Loopback is always allowed.
	// It may be called concurrently.
	Insecure func(registry string) bool
	// CertsDir holds Docker's per-registry certificate directories; see
	// DockerCertsDir. The *.crt files in <CertsDir>/<Reference.Registry> are
	// trusted for that registry in addition to the system roots. Client
	// certificates (*.cert, *.key) are not supported and are ignored. It
	// defaults to the location of a system-wide daemon.
	CertsDir string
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
	opts       Options
	unverified http.RoundTripper // for insecure registries
	http       *http.Client
	slots      chan struct{}

	mu        sync.Mutex
	private   map[string]*privateTransport // by registry
	hostSlots map[string]chan struct{}
	schemes   map[string]knownScheme // by host
	auth      map[string]authorization
	blocked   map[string]time.Time
	remaining map[string]int
}

// NewClient returns a Client.
func NewClient(opts Options) *Client {
	if opts.UserAgent == "" {
		opts.UserAgent = "stackstead/" + version.Get().Version
	}
	if opts.Transport == nil {
		opts.Transport = http.DefaultTransport.(*http.Transport).Clone()
	}
	if opts.CertsDir == "" {
		opts.CertsDir = DockerCertsDir(runtime.GOOS, "")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	c := &Client{
		opts:       opts,
		unverified: newUnverifiedTransport(opts.Transport),
		private:    map[string]*privateTransport{},
		slots:      make(chan struct{}, maxInFlight),
		hostSlots:  map[string]chan struct{}{},
		schemes:    map[string]knownScheme{},
		auth:       map[string]authorization{},
		blocked:    map[string]time.Time{},
		remaining:  map[string]int{},
	}
	c.http = &http.Client{Transport: ruleTransport{}, CheckRedirect: c.checkRedirect}
	return c
}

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
	resp, err := c.fetch(ctx, ref, request{method: http.MethodHead, path: manifestPath(ref, ""), accept: manifestAccept})
	if errors.Is(err, errNoHead) {
		_, digest, err := c.manifest(ctx, ref, ref.Digest)
		return digest, err
	}
	if err != nil {
		return "", err
	}
	if digest := resp.header.Get("Docker-Content-Digest"); digestPattern.MatchString(digest) {
		if ref.Digest != "" && strings.HasPrefix(digest, "sha256:") && strings.HasPrefix(ref.Digest, "sha256:") && digest != ref.Digest {
			return "", protocolError("%s answered with another digest than the one asked for", ref.Registry)
		}
		return digest, nil
	}
	_, digest, err := c.manifest(ctx, ref, ref.Digest)
	return digest, err
}

type manifestDocument struct {
	MediaType string `json:"mediaType"`
	Config    struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Manifests []struct {
		Digest   string `json:"digest"`
		Platform struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
			Variant      string `json:"variant"`
		} `json:"platform"`
	} `json:"manifests"`
}

// manifest GETs a manifest of ref's repository, by digest or else ref's tag,
// and returns it with its own digest.
func (c *Client) manifest(ctx context.Context, ref Reference, digest string) (manifestDocument, string, error) {
	var doc manifestDocument
	resp, err := c.fetch(ctx, ref, request{method: http.MethodGet, path: manifestPath(ref, digest), accept: manifestAccept, limit: maxManifestBytes})
	if err != nil {
		return doc, "", err
	}
	if digest != "" && !matchesDigest(resp.body, digest) {
		return doc, "", protocolError("%s sent a manifest that does not match its digest", ref.Registry)
	}
	if json.Unmarshal(resp.body, &doc) != nil {
		return doc, "", protocolError("%s sent a manifest that is not JSON", ref.Registry)
	}
	if doc.MediaType == "" {
		doc.MediaType, _, _ = strings.Cut(resp.header.Get("Content-Type"), ";")
	}
	if digest == "" {
		digest = sha256Digest(resp.body)
	}
	return doc, digest, nil
}

// Manifest fetches ref's manifest and resolves it for platform.
func (c *Client) Manifest(ctx context.Context, ref Reference, platform Platform) (Manifest, error) {
	doc, digest, err := c.manifest(ctx, ref, ref.Digest)
	if err != nil {
		return Manifest{}, err
	}
	out := Manifest{Digest: digest, MediaType: doc.MediaType, PlatformDigest: digest}
	if doc.MediaType == mediaOCIIndex || doc.MediaType == mediaDockerList || len(doc.Manifests) > 0 {
		out.PlatformDigest = selectPlatform(doc, platform)
		if out.PlatformDigest == "" {
			return Manifest{}, &Error{Kind: KindNotFound, Msg: fmt.Sprintf("%s has no image for %s/%s", ref, platform.OS, platform.Architecture)}
		}
		if !digestPattern.MatchString(out.PlatformDigest) {
			return Manifest{}, protocolError("%s sent an index with an invalid digest", ref.Registry)
		}
		if doc, _, err = c.manifest(ctx, ref, out.PlatformDigest); err != nil {
			return Manifest{}, err
		}
	}
	if !digestPattern.MatchString(doc.Config.Digest) {
		return Manifest{}, protocolError("%s sent a manifest without a usable config digest", ref.Registry)
	}
	out.ConfigDigest = doc.Config.Digest
	return out, nil
}

// normalizePlatform maps the daemon's machine names (/info) and the optional
// variants to the names used in images.
func normalizePlatform(p Platform) Platform {
	switch p.Architecture {
	case "x86_64", "x86-64":
		p.Architecture = "amd64"
	case "aarch64":
		p.Architecture = "arm64"
	case "armv8l":
		p.Architecture, p.Variant = "arm", "v8"
	case "armv7l", "armhf":
		p.Architecture, p.Variant = "arm", "v7"
	case "armv6l", "armel":
		p.Architecture, p.Variant = "arm", "v6"
	case "i386", "i686":
		p.Architecture = "386"
	}
	switch p.Architecture + "/" + p.Variant {
	case "amd64/v1", "arm64/v8", "arm64/8":
		p.Variant = ""
	case "arm/", "arm/7":
		p.Variant = "v7"
	case "arm/5", "arm/6", "arm/8":
		p.Variant = "v" + p.Variant
	}
	return p
}

// runnable lists the platforms a normalized host runs, best first, as the
// daemon does when it picks an image to pull.
func runnable(host Platform) []Platform {
	list := []Platform{host}
	add := func(architecture string, variants ...string) {
		for _, variant := range variants {
			list = append(list, Platform{OS: host.OS, Architecture: architecture, Variant: variant})
		}
	}
	switch host.Architecture {
	case "amd64":
		switch host.Variant {
		case "v4":
			add("amd64", "v3", "v2", "")
		case "v3":
			add("amd64", "v2", "")
		case "v2":
			add("amd64", "")
		}
		add("386", "")
	case "arm64":
		add("arm", "v8", "v7", "v6", "v5")
	case "arm":
		switch host.Variant {
		case "v8":
			add("arm", "v7", "v6", "v5")
		case "v7":
			add("arm", "v6", "v5")
		case "v6":
			add("arm", "v5")
		}
	}
	return list
}

// selectPlatform returns the digest of the best entry for want, or "".
func selectPlatform(doc manifestDocument, want Platform) string {
	want = normalizePlatform(want)
	digests := map[Platform]string{}
	fallback := ""
	for _, m := range doc.Manifests {
		got := normalizePlatform(Platform{OS: m.Platform.OS, Architecture: m.Platform.Architecture, Variant: m.Platform.Variant})
		if _, seen := digests[got]; !seen {
			digests[got] = m.Digest
		}
		if fallback == "" && want.Variant == "" && got.OS == want.OS && got.Architecture == want.Architecture {
			fallback = m.Digest
		}
	}
	for _, platform := range runnable(want) {
		if digest := digests[platform]; digest != "" {
			return digest
		}
	}
	return fallback
}

// Tags lists ref's repository tags. truncated is true when the page cap was hit.
func (c *Client) Tags(ctx context.Context, ref Reference) (tags []string, truncated bool, err error) {
	req := request{method: http.MethodGet, path: "/v2/" + ref.Repository + "/tags/list", query: "n=1000", accept: "application/json", limit: maxTagPageBytes}
	for range maxTagPages {
		resp, err := c.fetch(ctx, ref, req)
		if err != nil {
			return nil, false, err
		}
		var page struct {
			Tags []string `json:"tags"`
		}
		if json.Unmarshal(resp.body, &page) != nil {
			return nil, false, protocolError("%s sent a tag list that is not JSON", ref.Registry)
		}
		for _, tag := range page.Tags {
			if tagPattern.MatchString(tag) {
				tags = append(tags, tag)
			}
		}
		next, err := nextPage(ref, resp)
		if err != nil || next == nil {
			return tags, false, err
		}
		req.path, req.query = next.EscapedPath(), next.RawQuery
	}
	return tags, true, nil
}

// nextPage resolves the rel="next" link of a tag list page. Only the registry
// itself may be named.
func nextPage(ref Reference, resp *response) (*url.URL, error) {
	for _, header := range resp.header.Values("Link") {
		for _, link := range strings.Split(header, ",") {
			target, params, _ := strings.Cut(strings.TrimSpace(link), ";")
			if !strings.Contains(strings.ReplaceAll(params, `"`, ""), "rel=next") {
				continue
			}
			u, err := resp.url.Parse(strings.Trim(target, "<> "))
			if err != nil || u.Host != ref.APIHost() || u.Scheme != resp.url.Scheme || u.User != nil || !strings.HasPrefix(u.Path, "/v2/") {
				return nil, protocolError("%s sent a next-page link that leaves the registry", ref.Registry)
			}
			return u, nil
		}
	}
	return nil, nil
}

// ImageConfig fetches the config blob digest (Manifest.ConfigDigest) from
// ref's repository.
func (c *Client) ImageConfig(ctx context.Context, ref Reference, digest string) (ImageConfig, error) {
	if !digestPattern.MatchString(digest) {
		return ImageConfig{}, protocolError("invalid config digest")
	}
	resp, err := c.fetch(ctx, ref, request{method: http.MethodGet, path: "/v2/" + ref.Repository + "/blobs/" + digest, limit: maxConfigBytes})
	if err != nil {
		return ImageConfig{}, err
	}
	if !matchesDigest(resp.body, digest) {
		return ImageConfig{}, protocolError("%s sent a config that does not match its digest", ref.Registry)
	}
	var doc struct {
		Created string `json:"created"`
		Config  struct {
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
	}
	if json.Unmarshal(resp.body, &doc) != nil {
		return ImageConfig{}, protocolError("%s sent a config that is not JSON", ref.Registry)
	}
	created, err := time.Parse(time.RFC3339Nano, doc.Created)
	if err != nil {
		created = time.Time{}
	}
	return ImageConfig{Created: created, Labels: doc.Config.Labels}, nil
}

// RateLimitRemaining returns the last ratelimit-remaining value the registry
// (Reference.Registry) sent, if any.
func (c *Client) RateLimitRemaining(registry string) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.remaining[registry]
	return n, ok
}

func manifestPath(ref Reference, digest string) string {
	target := digest
	if target == "" {
		target = ref.Digest
	}
	if target == "" {
		target = ref.Tag
	}
	return "/v2/" + ref.Repository + "/manifests/" + target
}

func sha256Digest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func matchesDigest(body []byte, digest string) bool {
	if strings.HasPrefix(digest, "sha512:") {
		sum := sha512.Sum512(body)
		return digest == "sha512:"+hex.EncodeToString(sum[:])
	}
	return digest == sha256Digest(body)
}

func protocolError(format string, args ...any) *Error {
	return &Error{Kind: KindProtocol, Msg: fmt.Sprintf(format, args...)}
}
