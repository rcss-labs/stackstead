package regclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxErrorBytes  = 64 << 10
	maxRedirects   = 10
	defaultBackoff = time.Hour
	maxBackoff     = 24 * time.Hour

	// How long the scheme an insecure registry answered on is remembered. TLS
	// outlives the interval between checks; plain HTTP is re-examined soon, as
	// HTTPS may only have been down for a moment.
	tlsMemory   = 24 * time.Hour
	plainMemory = 10 * time.Minute
)

type knownScheme struct {
	name  string
	until time.Time
}

func (c *Client) rememberScheme(host, name string, life time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.schemes[host] = knownScheme{name, c.opts.Now().Add(life)}
}

func (c *Client) schemeOf(host string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	known := c.schemes[host]
	if !c.opts.Now().Before(known.until) {
		return ""
	}
	return known.name
}

// request is one registry API call. limit caps a successful body; 0 reads none.
type request struct {
	method, path, query, accept string
	limit                       int64
}

type response struct {
	status int
	header http.Header
	body   []byte
	url    *url.URL // after redirects
}

type redirectKey struct{}

type redirectRule struct {
	follow    bool
	allowHTTP bool
	transport http.RoundTripper // set by roundTrip
}

// newUnverifiedTransport skips certificate verification, as the daemon does for
// insecure registries. The alternative would be to send the same credentials
// over plain HTTP.
func newUnverifiedTransport(base http.RoundTripper) http.RoundTripper {
	transport, ok := base.(*http.Transport)
	if !ok {
		return base
	}
	unverified := transport.Clone()
	if unverified.TLSClientConfig == nil {
		unverified.TLSClientConfig = &tls.Config{}
	}
	unverified.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // only used for registries the daemon treats as insecure
	return unverified
}

// ruleTransport sends each request, redirects included, through the transport
// of the registry it is made for.
type ruleTransport struct{}

func (ruleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rule, _ := req.Context().Value(redirectKey{}).(redirectRule)
	if rule.transport == nil {
		return nil, errors.New("no transport for this request")
	}
	return rule.transport.RoundTrip(req)
}

var errorCodePattern = regexp.MustCompile(`^[A-Z_]{1,40}$`)

func withRedirects(ctx context.Context, rule redirectRule) context.Context {
	return context.WithValue(ctx, redirectKey{}, rule)
}

// checkRedirect follows redirects (blob CDNs) without credentials once the
// scheme or host changes. net/http alone would keep Authorization for
// subdomains and other ports.
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	rule, _ := req.Context().Value(redirectKey{}).(redirectRule)
	if !rule.follow {
		return http.ErrUseLastResponse
	}
	if via[0].URL.Scheme == "https" {
		// It answered, whatever becomes of the redirect.
		c.rememberScheme(via[0].URL.Host, "https", tlsMemory)
	}
	if len(via) >= maxRedirects {
		return errRefusedRedirect
	}
	if req.URL.Scheme != "https" && (req.URL.Scheme != "http" || !rule.allowHTTP) {
		return errRefusedRedirect
	}
	for _, previous := range append(via[1:len(via):len(via)], req) {
		if previous.URL.Scheme != via[0].URL.Scheme || previous.URL.Host != via[0].URL.Host {
			req.Header.Del("Authorization")
			req.Header.Del("Referer")
		}
	}
	return nil
}

var errRefusedRedirect = errors.New("redirect refused")

// insecure reports whether plain HTTP is allowed to registry.
func (c *Client) insecure(registry string) bool {
	host := registry
	if h, _, err := net.SplitHostPort(registry); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); host == "localhost" || ip != nil && ip.IsLoopback() {
		return true
	}
	return c.opts.Insecure != nil && c.opts.Insecure(registry)
}

// send performs r against ref's registry, falling back to plain HTTP for
// insecure registries that do not answer over HTTPS. A registry known to speak
// TLS is never retried in clear text: that would expose the login.
func (c *Client) send(ctx context.Context, ref Reference, r request, authorization string) (*response, error) {
	allowHTTP := c.insecure(ref.Registry)

	build := func(scheme string) func(context.Context) (*http.Request, error) {
		return func(ctx context.Context) (*http.Request, error) {
			u := scheme + "://" + ref.APIHost() + r.path
			if r.query != "" {
				u += "?" + r.query
			}
			req, err := http.NewRequestWithContext(ctx, r.method, u, nil)
			if err != nil {
				return nil, err
			}
			if r.accept != "" {
				req.Header.Set("Accept", r.accept)
			}
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			return req, nil
		}
	}
	rule := redirectRule{follow: true, allowHTTP: allowHTTP}
	probe := !allowHTTP || c.schemeOf(ref.APIHost()) != "http"
	if probe {
		resp, err := c.roundTrip(ctx, ref, rule, r.limit, build("https"))
		var e *Error
		if !allowHTTP || !errors.As(err, &e) || e.Kind != KindNetwork || c.schemeOf(ref.APIHost()) == "https" {
			return resp, err
		}
	}
	resp, err := c.roundTrip(ctx, ref, rule, r.limit, build("http"))
	if err == nil && probe {
		c.rememberScheme(ref.APIHost(), "http", plainMemory)
	}
	return resp, err
}

// acquire takes a per-host and then an overall slot.
func (c *Client) acquire(ctx context.Context, registry string) (release func(), err error) {
	c.mu.Lock()
	host, ok := c.hostSlots[registry]
	if !ok {
		host = make(chan struct{}, maxPerHost)
		c.hostSlots[registry] = host
	}
	c.mu.Unlock()
	select {
	case host <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		<-host
		return nil, ctx.Err()
	}
	return func() { <-c.slots; <-host }, nil
}

// limited returns an error while registry asked to be left alone.
func (c *Client) limited(registry string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	wait := c.blocked[registry].Sub(c.opts.Now())
	if wait <= 0 {
		return nil
	}
	return rateLimited(registry, wait)
}

func rateLimited(registry string, wait time.Duration) *Error {
	return &Error{Kind: KindRateLimited, RetryAfter: wait,
		Msg: fmt.Sprintf("%s is rate limiting requests; try again in %s", registry, wait.Round(time.Second))}
}

func (c *Client) backoff(header string) time.Duration {
	wait := defaultBackoff
	if seconds, err := strconv.ParseInt(header, 10, 64); err == nil && seconds > 0 {
		wait = time.Duration(min(seconds, int64(maxBackoff/time.Second))) * time.Second
	} else if at, err := http.ParseTime(header); err == nil && at.After(c.opts.Now()) {
		wait = at.Sub(c.opts.Now())
	}
	return min(wait, maxBackoff)
}

// roundTrip performs one HTTP exchange on behalf of ref's registry, holding a
// slot until the body is read. Errors name hosts only: URLs may carry signed
// query strings.
func (c *Client) roundTrip(ctx context.Context, ref Reference, rule redirectRule, limit int64, build func(context.Context) (*http.Request, error)) (*response, error) {
	// Callers can fill in a Reference themselves; the name becomes a file path.
	if !domainPattern.MatchString(ref.Registry) {
		return nil, protocolError("invalid registry name %q", ref.Registry)
	}
	release, err := c.acquire(ctx, ref.Registry)
	if err != nil {
		return nil, fmt.Errorf("regclient: %w", err)
	}
	defer release()
	if err := c.limited(ref.Registry); err != nil {
		return nil, err
	}
	if rule.transport, err = c.transportFor(ref.Registry); err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithTimeout(withRedirects(ctx, rule), requestTimeout)
	defer cancel()
	req, err := build(requestCtx)
	if err != nil {
		return nil, protocolError("cannot build a request for %s", ref.Registry)
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(ctx, req.URL.Host, err)
	}
	defer res.Body.Close()
	if req.URL.Scheme == "https" {
		c.rememberScheme(req.URL.Host, "https", tlsMemory)
	}

	out := &response{status: res.StatusCode, header: res.Header, url: res.Request.URL}
	c.noteRemaining(ref.Registry, res.Header.Get("ratelimit-remaining"))
	if res.StatusCode == http.StatusTooManyRequests {
		wait := c.backoff(res.Header.Get("Retry-After"))
		c.mu.Lock()
		c.blocked[ref.Registry] = c.opts.Now().Add(wait)
		c.mu.Unlock()
		return nil, rateLimited(ref.Registry, wait)
	}
	ok := res.StatusCode >= 200 && res.StatusCode < 300
	if !ok {
		limit = maxErrorBytes
	}
	if limit == 0 || req.Method == http.MethodHead {
		return out, nil
	}
	out.body, err = io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, transportError(ctx, req.URL.Host, err)
	}
	if int64(len(out.body)) > limit {
		if ok {
			return nil, protocolError("the response from %s is too large", ref.Registry)
		}
		out.body = nil
	}
	return out, nil
}

func (c *Client) noteRemaining(registry, header string) {
	value, _, _ := strings.Cut(header, ";")
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remaining[registry] = n
}

func transportError(ctx context.Context, host string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("regclient: %w", ctx.Err())
	}
	if errors.Is(err, errRefusedRedirect) {
		return protocolError("%s redirected to a place that is not allowed", host)
	}
	var (
		dns        *net.DNSError
		verify     *tls.CertificateVerificationError
		unknownCA  x509.UnknownAuthorityError
		netTimeout net.Error
	)
	reason := "connection failed"
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netTimeout) && netTimeout.Timeout():
		reason = "timed out"
	case errors.As(err, &dns):
		reason = "DNS lookup failed"
	case errors.As(err, &verify) || errors.As(err, &unknownCA):
		reason = "TLS certificate not trusted"
	}
	return &Error{Kind: KindNetwork, Msg: fmt.Sprintf("could not reach %s: %s", host, reason)}
}

// statusError describes a non-2xx answer. Only the registry's error code is
// repeated: free text could echo what was sent.
func statusError(ref Reference, resp *response) *Error {
	var body struct {
		Errors []struct {
			Code string `json:"code"`
		} `json:"errors"`
	}
	detail := ""
	if json.Unmarshal(resp.body, &body) == nil && len(body.Errors) > 0 && errorCodePattern.MatchString(body.Errors[0].Code) {
		detail = " (" + body.Errors[0].Code + ")"
	}
	switch resp.status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return authError(ref, "access denied"+detail)
	case http.StatusNotFound:
		return &Error{Kind: KindNotFound, Msg: fmt.Sprintf("%s was not found%s", ref, detail)}
	default:
		return protocolError("%s answered with status %d%s", ref.Registry, resp.status, detail)
	}
}

func authError(ref Reference, reason string) *Error {
	return &Error{Kind: KindAuth, Msg: fmt.Sprintf("%s: %s; log in as the stackstead user: sudo -u stackstead -H docker login %s", ref.Registry, reason, ref.Registry)}
}
