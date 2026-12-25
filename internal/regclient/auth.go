package regclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	maxTokenBytes    = 64 << 10
	defaultTokenLife = 60 * time.Second
	maxTokenLife     = time.Hour
	expiryMargin     = 10 * time.Second
)

// authorization is a cached Authorization header value.
type authorization struct {
	header  string
	expires time.Time
	// loginErr is why this is anonymous although a login may exist.
	loginErr error
}

var challengeParam = regexp.MustCompile(`([a-zA-Z_]+)\s*=\s*(?:"([^"]*)"|([^\s,]*))`)

// errNoHead reports a registry that does not support HEAD.
var errNoHead = errors.New("HEAD is not supported")

// fetch performs r, answering one authentication challenge from the registry.
func (c *Client) fetch(ctx context.Context, ref Reference, r request) (*response, error) {
	key := ref.Registry + "|" + ref.Repository
	c.mu.Lock()
	cached := c.auth[key]
	c.mu.Unlock()
	if !c.opts.Now().Before(cached.expires) {
		cached = authorization{}
	}
	resp, err := c.send(ctx, ref, r, cached.header)
	if err != nil {
		return nil, err
	}
	// A challenge from a redirect target is not the registry's to make.
	if resp.status == http.StatusUnauthorized && resp.url.Host == ref.APIHost() {
		granted, err := c.authorize(ctx, ref, resp)
		if err != nil {
			return nil, err
		}
		if resp, err = c.send(ctx, ref, r, granted.header); err != nil {
			return nil, err
		}
		cached = granted
		if resp.status >= 200 && resp.status < 300 {
			c.mu.Lock()
			c.auth[key] = granted
			c.mu.Unlock()
		}
	}
	if cached.loginErr != nil && refused(resp.status) {
		return nil, cached.loginErr
	}
	if r.method == http.MethodHead && (resp.status == http.StatusMethodNotAllowed || resp.status == http.StatusNotImplemented) {
		return nil, errNoHead
	}
	if resp.status < 200 || resp.status >= 300 {
		return nil, statusError(ref, resp)
	}
	return resp, nil
}

func (c *Client) credentials(ctx context.Context, ref Reference) (Credentials, bool, error) {
	if c.opts.Credentials == nil {
		return Credentials{}, false, nil
	}
	creds, ok, err := c.opts.Credentials.Get(ctx, ref.Registry)
	if err != nil {
		if ctx.Err() != nil {
			return Credentials{}, false, ctx.Err()
		}
		return Credentials{}, false, authError(ref, err.Error())
	}
	return creds, ok, nil
}

func refused(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

func basic(creds Credentials) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(creds.Username+":"+creds.Password))
}

// pickChallenge returns the scheme and parameters of the challenge to answer:
// Bearer, else Basic, else whatever came first.
func pickChallenge(headers []string) (scheme, params string) {
	for _, header := range headers {
		s, p, _ := strings.Cut(strings.TrimSpace(header), " ")
		if strings.EqualFold(s, "bearer") {
			return s, p
		}
		if scheme == "" || strings.EqualFold(s, "basic") && !strings.EqualFold(scheme, "basic") {
			scheme, params = s, p
		}
	}
	return scheme, params
}

// authorize answers the challenge in a 401 from the registry.
func (c *Client) authorize(ctx context.Context, ref Reference, challenged *response) (authorization, error) {
	scheme, rest := pickChallenge(challenged.header.Values("WWW-Authenticate"))
	params := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(rest, -1) {
		params[strings.ToLower(m[1])] = m[2] + m[3]
	}
	switch {
	case strings.EqualFold(scheme, "basic"):
		creds, ok, err := c.credentials(ctx, ref)
		if err != nil {
			return authorization{}, err
		}
		if !ok || creds.Password == "" {
			return authorization{}, authError(ref, "a login is required")
		}
		return authorization{header: basic(creds), expires: c.opts.Now().Add(defaultTokenLife)}, nil
	case strings.EqualFold(scheme, "bearer"):
		return c.token(ctx, ref, params)
	default:
		return authorization{}, authError(ref, "unsupported authentication challenge")
	}
}

// token gets a bearer token from the challenge's realm.
func (c *Client) token(ctx context.Context, ref Reference, params map[string]string) (authorization, error) {
	var none authorization
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Host == "" || realm.User != nil || realm.Fragment != "" ||
		(realm.Scheme != "https" && (realm.Scheme != "http" || !c.insecure(ref.Registry))) {
		return none, authError(ref, "the token address is not an HTTPS URL")
	}
	// As with docker pull, a broken login does not stop anonymous access.
	creds, ok, loginErr := c.credentials(ctx, ref)
	if ctx.Err() != nil {
		return none, fmt.Errorf("regclient: %w", ctx.Err())
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + ref.Repository + ":pull"
	}
	values := realm.Query()
	if params["service"] != "" {
		values.Set("service", params["service"])
	}
	values.Set("scope", scope)

	build := func(ctx context.Context) (*http.Request, error) {
		if ok && creds.IdentityToken != "" {
			values.Set("grant_type", "refresh_token")
			values.Set("refresh_token", creds.IdentityToken)
			values.Set("client_id", "stackstead")
			target := *realm
			target.RawQuery = ""
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), strings.NewReader(values.Encode()))
			if err == nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			return req, err
		}
		target := *realm
		target.RawQuery = values.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err == nil && ok {
			req.Header.Set("Authorization", basic(creds))
		}
		return req, err
	}
	// No redirects: they would replay the credential elsewhere.
	resp, err := c.roundTrip(ctx, ref, redirectRule{}, maxTokenBytes, build)
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Kind == KindProtocol {
			return none, protocolError("token request: %s", e.Msg)
		}
		return none, err
	}
	if resp.status >= 500 {
		return none, protocolError("the token server of %s answered with status %d", ref.Registry, resp.status)
	}
	if loginErr != nil && refused(resp.status) {
		return none, loginErr
	}
	if resp.status != http.StatusOK {
		return none, authError(ref, "the token request was refused")
	}
	var reply struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if json.Unmarshal(resp.body, &reply) != nil {
		return none, protocolError("%s sent a token response that is not JSON", ref.Registry)
	}
	token := reply.Token
	if token == "" {
		token = reply.AccessToken
	}
	if token == "" {
		return none, authError(ref, "the token response holds no token")
	}
	life := defaultTokenLife
	if reply.ExpiresIn > 0 {
		life = time.Duration(min(reply.ExpiresIn, int64(maxTokenLife/time.Second))) * time.Second
	}
	return authorization{header: "Bearer " + token, expires: c.opts.Now().Add(life - expiryMargin), loginErr: loginErr}, nil
}
