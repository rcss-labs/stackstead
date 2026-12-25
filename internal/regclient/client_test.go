package regclient_test

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/regclient"
	"github.com/rcss-labs/stackstead/internal/regclient/regtest"
)

type staticStore struct {
	creds regclient.Credentials
	err   error
}

func (s staticStore) Get(context.Context, string) (regclient.Credentials, bool, error) {
	return s.creds, s.creds != (regclient.Credentials{}), s.err
}

var login = staticStore{creds: regclient.Credentials{Username: "bob", Password: "fake-password"}}

func fake(t *testing.T) *regtest.Server {
	t.Helper()
	s := regtest.New()
	t.Cleanup(s.Close)
	return s
}

func fakeTLS(t *testing.T) *regtest.Server {
	t.Helper()
	s := regtest.NewTLS()
	t.Cleanup(s.Close)
	return s
}

// dialTo sends every host name to the fake, so tests can use registry names
// that are not loopback.
func dialTo(servers map[string]*regtest.Server) *http.Transport {
	return &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			s, ok := servers[host]
			if !ok {
				return nil, errors.New("unknown test host")
			}
			return (&net.Dialer{}).DialContext(ctx, network, s.Listener.Addr().String())
		},
	}
}

func ref(t *testing.T, s string) regclient.Reference {
	t.Helper()
	r, err := regclient.ParseReference(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func wantKind(t *testing.T, err error, kind regclient.Kind) *regclient.Error {
	t.Helper()
	var e *regclient.Error
	if !errors.As(err, &e) || e.Kind != kind {
		t.Fatalf("error = %v, want kind %q", err, kind)
	}
	return e
}

func count(s *regtest.Server, method, pathPart string) (n int) {
	for _, r := range s.Requests() {
		if r.Method == method && strings.Contains(r.Path, pathPart) {
			n++
		}
	}
	return n
}

var ctx = context.Background()

func TestHeadDigestUsesHeadAndAcceptHeaders(t *testing.T) {
	s := fake(t)
	digest, _ := s.PutImage("app", "1", regtest.Image{OS: "linux", Architecture: "amd64"})
	got, err := regclient.NewClient(regclient.Options{}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
	if err != nil || got != digest {
		t.Fatalf("HeadDigest = %q, %v; want %q", got, err, digest)
	}
	// The first request is the failed HTTPS attempt, which the handler never sees.
	reqs := s.Requests()
	if len(reqs) != 1 || reqs[0].Method != http.MethodHead {
		t.Fatalf("requests = %+v, want one HEAD", reqs)
	}
	accept := strings.Join(reqs[0].Header.Values("Accept"), ",")
	for _, media := range []string{regtest.MediaOCIIndex, regtest.MediaDockerList, regtest.MediaOCIManifest, regtest.MediaDockerManifest} {
		if !strings.Contains(accept, media) {
			t.Errorf("Accept %q lacks %s", accept, media)
		}
	}
	if ua := reqs[0].Header.Get("User-Agent"); !strings.HasPrefix(ua, "stackstead/") {
		t.Errorf("User-Agent = %q", ua)
	}
}

func TestHeadDigestFallsBackToGetAndHashes(t *testing.T) {
	s := fake(t)
	s.OmitDigest = true
	digest, _ := s.PutImage("app", "1", regtest.Image{})
	got, err := regclient.NewClient(regclient.Options{}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
	if err != nil || got != digest {
		t.Fatalf("HeadDigest = %q, %v; want %q", got, err, digest)
	}
	if count(s, "GET", "/manifests/") != 1 {
		t.Errorf("requests = %+v, want one GET", s.Requests())
	}
}

func TestMissingTagIsNotFound(t *testing.T) {
	s := fake(t)
	_, err := regclient.NewClient(regclient.Options{}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
	wantKind(t, err, regclient.KindNotFound)
}

func TestManifestResolvesPlatformAndImageConfig(t *testing.T) {
	s := fake(t)
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	index, manifests := s.PutIndex("app", "1",
		regtest.Image{OS: "linux", Architecture: "amd64"},
		regtest.Image{OS: "linux", Architecture: "arm", Variant: "v6"},
		regtest.Image{OS: "linux", Architecture: "arm", Variant: "v7"},
		regtest.Image{OS: "linux", Architecture: "arm64", Variant: "v8", Created: created, Labels: map[string]string{"org.opencontainers.image.version": "1.0"}},
	)
	c := regclient.NewClient(regclient.Options{})
	r := ref(t, s.Host()+"/app:1")

	// The daemon reports aarch64 and x86_64, images say arm64 and amd64.
	for platform, want := range map[regclient.Platform]string{
		{OS: "linux", Architecture: "x86_64"}:               manifests[0],
		{OS: "linux", Architecture: "armv7l"}:               manifests[2],
		{OS: "linux", Architecture: "arm", Variant: "v6"}:   manifests[1],
		{OS: "linux", Architecture: "aarch64"}:              manifests[3],
		{OS: "linux", Architecture: "arm64", Variant: "v8"}: manifests[3],
	} {
		m, err := c.Manifest(ctx, r, platform)
		if err != nil || m.Digest != index || m.PlatformDigest != want || m.MediaType != regtest.MediaOCIIndex {
			t.Errorf("Manifest(%+v) = %+v, %v; want platform %s", platform, m, err, want)
		}
	}
	_, err := c.Manifest(ctx, r, regclient.Platform{OS: "linux", Architecture: "s390x"})
	wantKind(t, err, regclient.KindNotFound)

	m, err := c.Manifest(ctx, r, regclient.Platform{OS: "linux", Architecture: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := c.ImageConfig(ctx, r, m.ConfigDigest)
	if err != nil || !cfg.Created.Equal(created) || cfg.Labels["org.opencontainers.image.version"] != "1.0" {
		t.Errorf("ImageConfig = %+v, %v", cfg, err)
	}
}

func TestManifestOfSingleImage(t *testing.T) {
	s := fake(t)
	digest, config := s.PutImage("app", "1", regtest.Image{OS: "linux", Architecture: "amd64"})
	m, err := regclient.NewClient(regclient.Options{}).Manifest(ctx, ref(t, s.Host()+"/app:1"), regclient.Platform{OS: "linux", Architecture: "amd64"})
	want := regclient.Manifest{Digest: digest, MediaType: regtest.MediaOCIManifest, PlatformDigest: digest, ConfigDigest: config}
	if err != nil || m != want {
		t.Errorf("Manifest = %+v, %v; want %+v", m, err, want)
	}
}

func TestContentNotMatchingItsDigestIsRejected(t *testing.T) {
	s := fake(t)
	_, config := s.PutImage("app", "1", regtest.Image{})
	s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		_, _ = w.Write([]byte(`{"mediaType":"` + regtest.MediaOCIManifest + `","config":{"digest":"` + config + `"}}`))
		return true
	}
	c := regclient.NewClient(regclient.Options{})
	_, err := c.ImageConfig(ctx, ref(t, s.Host()+"/app:1"), config)
	wantKind(t, err, regclient.KindProtocol)
	_, err = c.Manifest(ctx, ref(t, s.Host()+"/app@sha256:"+strings.Repeat("b", 64)), regclient.Platform{})
	wantKind(t, err, regclient.KindProtocol)
	_, err = c.ImageConfig(ctx, ref(t, s.Host()+"/app:1"), "sha256:../../x")
	wantKind(t, err, regclient.KindProtocol)
}

func TestBearerChallengeAnonymousAndWithBasicCredentials(t *testing.T) {
	for name, store := range map[string]regclient.CredentialStore{"anonymous": nil, "basic": login} {
		t.Run(name, func(t *testing.T) {
			s := fake(t)
			s.Auth = regtest.AuthBearer
			if store != nil {
				s.Username, s.Password = "bob", "fake-password"
			}
			digest, _ := s.PutImage("o/app", "1", regtest.Image{})
			got, err := regclient.NewClient(regclient.Options{Credentials: store}).HeadDigest(ctx, ref(t, s.Host()+"/o/app:1"))
			if err != nil || got != digest {
				t.Fatalf("HeadDigest = %q, %v", got, err)
			}
			for _, r := range s.Requests() {
				if r.Path == "/token" && (r.Query.Get("scope") != "repository:o/app:pull" || r.Query.Get("service") != "fake") {
					t.Errorf("token query = %v", r.Query)
				}
			}
		})
	}
}

func TestBasicChallenge(t *testing.T) {
	s := fake(t)
	s.Auth, s.Username, s.Password = regtest.AuthBasic, "bob", "fake-password"
	digest, _ := s.PutImage("app", "1", regtest.Image{})
	r := ref(t, s.Host()+"/app:1")
	got, err := regclient.NewClient(regclient.Options{Credentials: login}).HeadDigest(ctx, r)
	if err != nil || got != digest {
		t.Fatalf("HeadDigest = %q, %v", got, err)
	}
	_, err = regclient.NewClient(regclient.Options{}).HeadDigest(ctx, r)
	e := wantKind(t, err, regclient.KindAuth)
	if !strings.Contains(e.Msg, "docker login "+s.Host()) {
		t.Errorf("Msg = %q, want the login command", e.Msg)
	}
}

func TestRejectedCredentialsAreNotEchoed(t *testing.T) {
	for _, mode := range []regtest.AuthMode{regtest.AuthBasic, regtest.AuthBearer} {
		s := fake(t)
		s.Auth, s.Username, s.Password = mode, "bob", "other"
		// A hostile registry repeats what it was sent in its error body.
		s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("Authorization") == "" {
				return false
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"code":"` + r.Header.Get("Authorization") + `","message":"fake-password"}]}`))
			return true
		}
		_, err := regclient.NewClient(regclient.Options{Credentials: login}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
		e := wantKind(t, err, regclient.KindAuth)
		if strings.Contains(e.Msg, "fake-password") || strings.Contains(e.Msg, "Ym9iOmZha2UtcGFzc3dvcmQ") {
			t.Errorf("Msg echoes the credential: %q", e.Msg)
		}
	}
}

func TestCredentialStoreFailureIsAuthError(t *testing.T) {
	s := fake(t)
	s.Auth = regtest.AuthBasic
	_, err := regclient.NewClient(regclient.Options{Credentials: staticStore{err: errors.New("helper exploded")}}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
	if e := wantKind(t, err, regclient.KindAuth); !strings.Contains(e.Msg, "helper exploded") {
		t.Errorf("Msg = %q", e.Msg)
	}
}

func TestIdentityTokenUsesRefreshGrant(t *testing.T) {
	s := fake(t)
	s.Auth, s.IdentityToken, s.Username = regtest.AuthBearer, "fake-identity", "unused"
	s.PutImage("app", "1", regtest.Image{})
	store := staticStore{creds: regclient.Credentials{IdentityToken: "fake-identity"}}
	if _, err := regclient.NewClient(regclient.Options{Credentials: store}).HeadDigest(ctx, ref(t, s.Host()+"/app:1")); err != nil {
		t.Fatal(err)
	}
	for _, r := range s.Requests() {
		if r.Path != "/token" {
			continue
		}
		if r.Method != http.MethodPost || r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "fake-identity" ||
			r.Form.Get("scope") != "repository:app:pull" || r.Header.Get("Authorization") != "" || len(r.Query) != 0 {
			t.Errorf("token request = %+v", r)
		}
	}
	if count(s, "POST", "/token") != 1 {
		t.Errorf("requests = %+v", s.Requests())
	}
}

func TestTokenCachedUntilExpiry(t *testing.T) {
	s := fake(t)
	s.Auth, s.TokenTTL = regtest.AuthBearer, 120
	s.PutImage("app", "1", regtest.Image{})
	var mu sync.Mutex
	now := time.Now()
	c := regclient.NewClient(regclient.Options{Now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }})
	head := func() {
		t.Helper()
		if _, err := c.HeadDigest(ctx, ref(t, s.Host()+"/app:1")); err != nil {
			t.Fatal(err)
		}
	}
	head()
	mu.Lock()
	now = now.Add(100 * time.Second)
	mu.Unlock()
	head()
	if got := count(s, "GET", "/token"); got != 1 {
		t.Fatalf("token requests = %d, want 1", got)
	}
	mu.Lock()
	now = now.Add(15 * time.Second)
	mu.Unlock()
	head()
	if got := count(s, "GET", "/token"); got != 2 {
		t.Errorf("token requests = %d, want 2 after expiry", got)
	}
}

func TestCredentialsNotSentToHTTPRealm(t *testing.T) {
	registry, evil := fakeTLS(t), fake(t)
	registry.Auth = regtest.AuthBearer
	servers := map[string]*regtest.Server{"registry.test": registry, "evil.test": evil}
	c := regclient.NewClient(regclient.Options{Credentials: login, Transport: dialTo(servers)})
	for _, realm := range []string{
		"http://evil.test/token", "http://registry.test/token", "ftp://evil.test/token", "file:///etc/passwd",
		"//evil.test/token", "/token", "https://user:pw@evil.test/token",
	} {
		registry.Configure(func() { registry.Realm = realm })
		_, err := c.HeadDigest(ctx, ref(t, "registry.test/app:1"))
		wantKind(t, err, regclient.KindAuth)
	}
	if reqs := evil.Requests(); len(reqs) != 0 {
		t.Errorf("the HTTP realm was called: %+v", reqs)
	}
	for _, r := range registry.Requests() {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("credentials sent with %s %s", r.Method, r.Path)
		}
	}
}

func TestTokenRequestRedirectRefused(t *testing.T) {
	registry, other := fakeTLS(t), fakeTLS(t)
	registry.Auth = regtest.AuthBearer
	registry.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/token" {
			return false
		}
		http.Redirect(w, r, "https://other.test/token", http.StatusTemporaryRedirect)
		return true
	}
	servers := map[string]*regtest.Server{"registry.test": registry, "other.test": other}
	for _, creds := range []regclient.Credentials{login.creds, {IdentityToken: "fake-identity"}} {
		c := regclient.NewClient(regclient.Options{Credentials: staticStore{creds: creds}, Transport: dialTo(servers)})
		_, err := c.HeadDigest(ctx, ref(t, "registry.test/app:1"))
		wantKind(t, err, regclient.KindAuth)
	}
	if reqs := other.Requests(); len(reqs) != 0 {
		t.Errorf("the token redirect was followed: %+v", reqs)
	}
}

func TestPlainHTTPOnlyForInsecureRegistries(t *testing.T) {
	s := fake(t)
	digest, _ := s.PutImage("app", "1", regtest.Image{})
	transport := dialTo(map[string]*regtest.Server{"registry.test": s})
	r := ref(t, "registry.test/app:1")
	_, err := regclient.NewClient(regclient.Options{Transport: transport}).HeadDigest(ctx, r)
	wantKind(t, err, regclient.KindNetwork)
	if reqs := s.Requests(); len(reqs) != 0 {
		t.Fatalf("plain HTTP used: %+v", reqs)
	}
	insecure := func(registry string) bool { return registry == "registry.test" }
	got, err := regclient.NewClient(regclient.Options{Transport: transport, Insecure: insecure}).HeadDigest(ctx, r)
	if err != nil || got != digest {
		t.Errorf("insecure registry: %q, %v", got, err)
	}
}

func TestAuthorizationDroppedOnCrossHostRedirect(t *testing.T) {
	// The CDN is a subdomain, to which net/http would forward Authorization.
	registry, cdn := fakeTLS(t), fakeTLS(t)
	registry.Auth, registry.Username, registry.Password = regtest.AuthBasic, "bob", "fake-password"
	_, config := registry.PutImage("app", "1", regtest.Image{Labels: map[string]string{"a": "b"}})
	body := []byte(`{"config":{"Labels":{"a":"b"}}}`)
	digest := cdn.PutBlob("app", body)
	registry.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		if _, _, ok := r.BasicAuth(); !ok || !strings.Contains(r.URL.Path, "/blobs/") {
			return false
		}
		http.Redirect(w, r, "https://cdn.registry.test/v2/app/blobs/"+digest, http.StatusTemporaryRedirect)
		return true
	}
	servers := map[string]*regtest.Server{"registry.test": registry, "cdn.registry.test": cdn}
	c := regclient.NewClient(regclient.Options{Credentials: login, Transport: dialTo(servers)})
	cfg, err := c.ImageConfig(ctx, ref(t, "registry.test/app:1"), digest)
	if err != nil || cfg.Labels["a"] != "b" {
		t.Fatalf("ImageConfig(%s) = %+v, %v (%s)", digest, cfg, err, config)
	}
	reqs := cdn.Requests()
	if len(reqs) != 1 || reqs[0].Header.Get("Authorization") != "" {
		t.Errorf("CDN requests = %+v, want one without Authorization", reqs)
	}
}

func TestChallengeFromRedirectTargetIsNotAnswered(t *testing.T) {
	registry, cdn := fakeTLS(t), fakeTLS(t)
	cdn.Auth, cdn.Username, cdn.Password = regtest.AuthBasic, "bob", "fake-password"
	registry.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, "https://cdn.test"+r.URL.Path, http.StatusTemporaryRedirect)
		return true
	}
	servers := map[string]*regtest.Server{"registry.test": registry, "cdn.test": cdn}
	c := regclient.NewClient(regclient.Options{Credentials: login, Transport: dialTo(servers)})
	_, err := c.HeadDigest(ctx, ref(t, "registry.test/app:1"))
	wantKind(t, err, regclient.KindAuth)
	for _, r := range cdn.Requests() {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("credentials sent to the redirect target: %+v", r)
		}
	}
}

func TestRedirectToPlainHTTPRefused(t *testing.T) {
	registry, plain := fakeTLS(t), fake(t)
	registry.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, "http://plain.test/x?signature=fake-signature", http.StatusFound)
		return true
	}
	servers := map[string]*regtest.Server{"registry.test": registry, "plain.test": plain}
	_, err := regclient.NewClient(regclient.Options{Transport: dialTo(servers)}).HeadDigest(ctx, ref(t, "registry.test/app:1"))
	var e *regclient.Error
	if !errors.As(err, &e) || strings.Contains(e.Msg, "fake-signature") {
		t.Errorf("error = %v", err)
	}
	if reqs := plain.Requests(); len(reqs) != 0 {
		t.Errorf("redirect to HTTP followed: %+v", reqs)
	}
}

func TestTagListFollowsLinkAndCapsPages(t *testing.T) {
	s := fake(t)
	s.PageSize = 2
	s.SetTags("app", "1", "2", "3", "4", "5")
	c := regclient.NewClient(regclient.Options{})
	tags, truncated, err := c.Tags(ctx, ref(t, s.Host()+"/app:1"))
	if err != nil || truncated || !slices.Equal(tags, []string{"1", "2", "3", "4", "5"}) {
		t.Fatalf("Tags = %v, %v, %v", tags, truncated, err)
	}
	if got := s.Requests()[0].Query.Get("n"); got != "1000" {
		t.Errorf("n = %q", got)
	}

	many := make([]string, 50)
	for i := range many {
		many[i] = "t"
	}
	s.SetTags("big", many...)
	before := count(s, "GET", "/v2/big/")
	tags, truncated, err = c.Tags(ctx, ref(t, s.Host()+"/big:1"))
	if err != nil || !truncated || len(tags) != 40 || count(s, "GET", "/v2/big/")-before != 20 {
		t.Errorf("Tags = %d, %v, %v after %d pages", len(tags), truncated, err, count(s, "GET", "/v2/big/")-before)
	}
}

func TestTagListLinkToAnotherHostRefused(t *testing.T) {
	registry, other := fakeTLS(t), fakeTLS(t)
	registry.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Link", `<https://other.test/v2/app/tags/list>; rel="next"`)
		_, _ = w.Write([]byte(`{"tags":["1"]}`))
		return true
	}
	servers := map[string]*regtest.Server{"registry.test": registry, "other.test": other}
	_, _, err := regclient.NewClient(regclient.Options{Transport: dialTo(servers)}).Tags(ctx, ref(t, "registry.test/app:1"))
	wantKind(t, err, regclient.KindProtocol)
	if reqs := other.Requests(); len(reqs) != 0 {
		t.Errorf("followed: %+v", reqs)
	}
}

func TestBodyCapsEnforced(t *testing.T) {
	s := fake(t)
	size := 0
	s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"token":"` + strings.Repeat("a", 64<<10) + `"}`))
			return true
		}
		if size == 0 {
			return false
		}
		_, _ = w.Write([]byte(`{"tags":[],"x":"` + strings.Repeat("a", size) + `"}`))
		return true
	}
	c := regclient.NewClient(regclient.Options{})
	r := ref(t, s.Host()+"/app:1")
	digest := "sha256:" + strings.Repeat("a", 64)

	size = 4 << 20
	_, err := c.Manifest(ctx, r, regclient.Platform{})
	wantCap(t, err)
	size = 1 << 20
	_, _, err = c.Tags(ctx, r)
	wantCap(t, err)
	_, err = c.ImageConfig(ctx, r, digest)
	wantCap(t, err)

	size = 0
	s.Configure(func() { s.Auth = regtest.AuthBearer })
	_, err = c.HeadDigest(ctx, r)
	wantCap(t, err)
}

func wantCap(t *testing.T, err error) {
	t.Helper()
	var e *regclient.Error
	if !errors.As(err, &e) || !strings.Contains(e.Msg, "too large") {
		t.Errorf("error = %v, want a size cap error", err)
	}
}

func TestRateLimitedRegistrySkippedUntilRetryAfter(t *testing.T) {
	s, other := fake(t), fake(t)
	s.PutImage("app", "1", regtest.Image{})
	other.PutImage("app", "1", regtest.Image{})
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	c := regclient.NewClient(regclient.Options{Now: func() time.Time { return now }})
	r := ref(t, s.Host()+"/app:1")
	// Each case moves the clock past its own wait, so no block carries over.
	for _, tc := range []struct {
		header string
		wait   time.Duration
	}{
		{"120", 2 * time.Minute},
		{"", time.Hour},
		{"date", 10 * time.Minute},
		{"999999999999", 24 * time.Hour},
	} {
		header, wait := tc.header, tc.wait
		if header == "date" {
			header = now.Add(wait).Format(http.TimeFormat)
		}
		s.Configure(func() { s.TooMany, s.RetryAfter = true, header })
		_, err := c.HeadDigest(ctx, r)
		if e := wantKind(t, err, regclient.KindRateLimited); e.RetryAfter != wait {
			t.Errorf("Retry-After %q: %v, want %v", header, e.RetryAfter, wait)
		}
		s.Configure(func() { s.TooMany = false })
		before := len(s.Requests())
		now = now.Add(wait - time.Second)
		_, err = c.HeadDigest(ctx, r)
		if e := wantKind(t, err, regclient.KindRateLimited); e.RetryAfter != time.Second {
			t.Errorf("remaining = %v", e.RetryAfter)
		}
		if len(s.Requests()) != before {
			t.Error("a blocked registry was called")
		}
		if _, err := c.HeadDigest(ctx, ref(t, other.Host()+"/app:1")); err != nil {
			t.Errorf("other registry: %v", err)
		}
		now = now.Add(time.Second)
		if _, err := c.HeadDigest(ctx, r); err != nil {
			t.Errorf("after the wait: %v", err)
		}
	}
}

func TestRateLimitRemainingRecorded(t *testing.T) {
	s := fake(t)
	s.PutImage("app", "1", regtest.Image{})
	s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("ratelimit-remaining", "76;w=21600")
		return false
	}
	c := regclient.NewClient(regclient.Options{})
	if _, ok := c.RateLimitRemaining(s.Host()); ok {
		t.Error("value before any request")
	}
	if _, err := c.HeadDigest(ctx, ref(t, s.Host()+"/app:1")); err != nil {
		t.Fatal(err)
	}
	if n, ok := c.RateLimitRemaining(s.Host()); !ok || n != 76 {
		t.Errorf("RateLimitRemaining = %d, %v", n, ok)
	}
}

func TestRequestsInFlightAreLimited(t *testing.T) {
	servers := []*regtest.Server{fake(t), fake(t), fake(t)}
	var mu sync.Mutex
	inFlight := map[*regtest.Server]int{}
	total, peakTotal, peakHost := 0, 0, 0
	for _, s := range servers {
		s.PutImage("app", "1", regtest.Image{})
		s.Intercept = func(http.ResponseWriter, *http.Request) bool {
			mu.Lock()
			inFlight[s]++
			total++
			peakTotal, peakHost = max(peakTotal, total), max(peakHost, inFlight[s])
			mu.Unlock()
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			inFlight[s]--
			total--
			mu.Unlock()
			return false
		}
	}
	c := regclient.NewClient(regclient.Options{})
	var wg sync.WaitGroup
	for range 4 {
		for _, s := range servers {
			r := ref(t, s.Host()+"/app:1")
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := c.HeadDigest(ctx, r); err != nil {
					t.Error(err)
				}
			}()
		}
	}
	wg.Wait()
	if peakTotal > 4 || peakHost > 2 {
		t.Errorf("peak in flight: %d overall, %d per host", peakTotal, peakHost)
	}
}

func TestCancelledContextIsReported(t *testing.T) {
	s := fake(t)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := regclient.NewClient(regclient.Options{}).HeadDigest(cancelled, ref(t, s.Host()+"/app:1"))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
}

func TestInsecureRegistryWithUntrustedCertificateUsesTLS(t *testing.T) {
	s := fakeTLS(t)
	s.Auth, s.Username, s.Password = regtest.AuthBearer, "bob", "fake-password"
	digest, _ := s.PutImage("app", "1", regtest.Image{})
	// Loopback counts as insecure, as in Docker, so the certificate is not checked.
	got, err := regclient.NewClient(regclient.Options{Credentials: login}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
	if err != nil || got != digest {
		t.Errorf("insecure registry: %q, %v; want %q", got, err, digest)
	}

	verifying := dialTo(map[string]*regtest.Server{"registry.test": s})
	verifying.TLSClientConfig = nil
	before := len(s.Requests())
	_, err = regclient.NewClient(regclient.Options{Transport: verifying}).HeadDigest(ctx, ref(t, "registry.test/app:1"))
	wantKind(t, err, regclient.KindNetwork)
	if len(s.Requests()) != before {
		t.Error("a registry that is not insecure was used with an untrusted certificate")
	}
}

// insecureWorld is an insecure registry with separate servers on ports 443 and
// 80, of which the first can be down.
type insecureWorld struct {
	secure, plain *regtest.Server
	tlsDown       bool
	now           time.Time
	client        *regclient.Client
}

func newInsecureWorld(t *testing.T) *insecureWorld {
	t.Helper()
	w := &insecureWorld{secure: fakeTLS(t), plain: fake(t), now: time.Now()}
	for _, s := range []*regtest.Server{w.secure, w.plain} {
		s.PutImage("app", "1", regtest.Image{})
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			target := w.plain
			if addr == "registry.test:443" {
				target = w.secure
			}
			if !strings.HasPrefix(addr, "registry.test:") || target == w.secure && w.tlsDown {
				return nil, errors.New("connection refused")
			}
			return (&net.Dialer{}).DialContext(ctx, network, target.Listener.Addr().String())
		},
	}
	w.client = regclient.NewClient(regclient.Options{
		Credentials: login,
		Transport:   transport,
		Insecure:    func(string) bool { return true },
		Now:         func() time.Time { return w.now },
	})
	return w
}

func TestNoPlainHTTPAfterRegistryAnsweredOverTLS(t *testing.T) {
	r := ref(t, "registry.test/app:1")
	t.Run("registry stops answering", func(t *testing.T) {
		w := newInsecureWorld(t)
		if _, err := w.client.HeadDigest(ctx, r); err != nil {
			t.Fatal(err)
		}
		w.tlsDown = true
		_, err := w.client.HeadDigest(ctx, r)
		wantKind(t, err, regclient.KindNetwork)
		if reqs := w.plain.Requests(); len(reqs) != 0 {
			t.Errorf("fell back to plain HTTP: %+v", reqs)
		}
	})
	t.Run("redirect target is unreachable", func(t *testing.T) {
		w := newInsecureWorld(t)
		w.secure.Intercept = func(rw http.ResponseWriter, req *http.Request) bool {
			http.Redirect(rw, req, "https://cdn.test/blob", http.StatusTemporaryRedirect)
			return true
		}
		_, err := w.client.HeadDigest(ctx, r)
		wantKind(t, err, regclient.KindNetwork)
		if reqs := w.plain.Requests(); len(reqs) != 0 {
			t.Errorf("fell back to plain HTTP: %+v", reqs)
		}
	})
}

func TestPlainHTTPRegistryIsProbedForTLSAgain(t *testing.T) {
	w := newInsecureWorld(t)
	w.tlsDown = true
	r := ref(t, "registry.test/app:1")
	head := func() {
		t.Helper()
		if _, err := w.client.HeadDigest(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	head()
	w.tlsDown = false
	w.now = w.now.Add(time.Hour)
	head()
	if len(w.plain.Requests()) != 1 || len(w.secure.Requests()) != 1 {
		t.Errorf("%d plain and %d TLS requests, want 1 and 1", len(w.plain.Requests()), len(w.secure.Requests()))
	}
}

func TestManifestAcceptsPlatformsTheHostCanRun(t *testing.T) {
	arm := func(variant string) regtest.Image {
		return regtest.Image{OS: "linux", Architecture: "arm", Variant: variant}
	}
	other := regtest.Image{OS: "linux", Architecture: "s390x"}
	for name, tc := range map[string]struct {
		host   regclient.Platform
		images []regtest.Image
		want   int
	}{
		"armv7 runs v6":               {regclient.Platform{OS: "linux", Architecture: "armv7l"}, []regtest.Image{other, arm("v5"), arm("v6")}, 2},
		"arm without variant is v7":   {regclient.Platform{OS: "linux", Architecture: "armv7l"}, []regtest.Image{arm("v6"), arm("")}, 1},
		"arm64 runs 32-bit arm":       {regclient.Platform{OS: "linux", Architecture: "aarch64"}, []regtest.Image{other, arm("v6"), arm("v7")}, 2},
		"amd64 runs 386":              {regclient.Platform{OS: "linux", Architecture: "x86_64"}, []regtest.Image{other, {OS: "linux", Architecture: "386"}}, 1},
		"amd64 is preferred over 386": {regclient.Platform{OS: "linux", Architecture: "x86_64"}, []regtest.Image{{OS: "linux", Architecture: "386"}, {OS: "linux", Architecture: "amd64"}}, 1},
		"amd64 v1 is the plain amd64": {regclient.Platform{OS: "linux", Architecture: "x86_64"}, []regtest.Image{{OS: "linux", Architecture: "amd64", Variant: "v3"}, {OS: "linux", Architecture: "amd64", Variant: "v1"}}, 1},
		"armv6 does not run v7":       {regclient.Platform{OS: "linux", Architecture: "armv6l"}, []regtest.Image{arm("v7")}, -1},
	} {
		t.Run(name, func(t *testing.T) {
			s := fake(t)
			_, manifests := s.PutIndex("app", "1", tc.images...)
			m, err := regclient.NewClient(regclient.Options{}).Manifest(ctx, ref(t, s.Host()+"/app:1"), tc.host)
			if tc.want < 0 {
				wantKind(t, err, regclient.KindNotFound)
				return
			}
			if err != nil || m.PlatformDigest != manifests[tc.want] {
				t.Errorf("Manifest = %+v, %v; want platform %s of %v", m, err, manifests[tc.want], manifests)
			}
		})
	}
}

func TestSupportedChallengeFoundAmongSeveral(t *testing.T) {
	s := fake(t)
	s.Auth, s.Username, s.Password = regtest.AuthBasic, "bob", "fake-password"
	digest, _ := s.PutImage("app", "1", regtest.Image{})
	s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "" {
			return false
		}
		w.Header().Add("WWW-Authenticate", "Negotiate")
		w.Header().Add("WWW-Authenticate", `Basic realm="fake"`)
		w.WriteHeader(http.StatusUnauthorized)
		return true
	}
	got, err := regclient.NewClient(regclient.Options{Credentials: login}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
	if err != nil || got != digest {
		t.Errorf("HeadDigest = %q, %v; want %q", got, err, digest)
	}
}

func TestTokenServerOutageIsNotAnAuthError(t *testing.T) {
	s := fake(t)
	s.Auth = regtest.AuthBearer
	s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/token" {
			return false
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	_, err := regclient.NewClient(regclient.Options{}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
	if e := wantKind(t, err, regclient.KindProtocol); strings.Contains(e.Msg, "docker login") {
		t.Errorf("Msg = %q, but logging in does not help", e.Msg)
	}
}

func TestCachedTokenStaysWithItsRegistryAndRepository(t *testing.T) {
	first, second := fake(t), fake(t)
	for _, s := range []*regtest.Server{first, second} {
		s.Auth = regtest.AuthBearer
		s.PutImage("app", "1", regtest.Image{})
		s.PutImage("other", "1", regtest.Image{})
	}
	c := regclient.NewClient(regclient.Options{})
	for _, name := range []string{first.Host() + "/app:1", first.Host() + "/other:1", second.Host() + "/app:1"} {
		if _, err := c.HeadDigest(ctx, ref(t, name)); err != nil {
			t.Fatal(err)
		}
	}
	// The first request for each repository of each registry carries no token yet.
	seen := map[string]bool{}
	for _, r := range append(first.Requests(), second.Requests()...) {
		if key := r.Host + r.Path; r.Path != "/token" && !seen[key] {
			seen[key] = true
			if r.Header.Get("Authorization") != "" {
				t.Errorf("%s got a token issued for something else", key)
			}
		}
	}
}

func TestTokenRealmOfRedirectTargetGetsNoCredentials(t *testing.T) {
	registry, cdn := fakeTLS(t), fakeTLS(t)
	cdn.Auth = regtest.AuthBearer
	registry.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, "https://cdn.test"+r.URL.Path, http.StatusTemporaryRedirect)
		return true
	}
	servers := map[string]*regtest.Server{"registry.test": registry, "cdn.test": cdn}
	c := regclient.NewClient(regclient.Options{Credentials: login, Transport: dialTo(servers)})
	_, err := c.HeadDigest(ctx, ref(t, "registry.test/app:1"))
	wantKind(t, err, regclient.KindAuth)
	if count(cdn, "GET", "/token") != 0 {
		t.Errorf("the login was sent to a realm the redirect target chose: %+v", cdn.Requests())
	}
}

func TestAuthorizationDroppedOnRedirectToPlainHTTP(t *testing.T) {
	w := newInsecureWorld(t)
	w.secure.Auth, w.secure.Username, w.secure.Password = regtest.AuthBasic, "bob", "fake-password"
	w.secure.Intercept = func(rw http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "" {
			return false
		}
		http.Redirect(rw, r, "http://registry.test"+r.URL.Path, http.StatusTemporaryRedirect)
		return true
	}
	if _, err := w.client.HeadDigest(ctx, ref(t, "registry.test/app:1")); err != nil {
		t.Fatal(err)
	}
	reqs := w.plain.Requests()
	if len(reqs) != 1 || reqs[0].Header.Get("Authorization") != "" {
		t.Errorf("plain HTTP requests = %+v, want one without Authorization", reqs)
	}
}

func TestBrokenHelperOnlyMattersWhenAnonymousAccessIsRefused(t *testing.T) {
	broken := staticStore{err: errors.New("helper exploded")}
	head := func(s *regtest.Server) error {
		_, err := regclient.NewClient(regclient.Options{Credentials: broken}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
		return err
	}
	public := fake(t)
	public.Auth = regtest.AuthBearer
	public.PutImage("app", "1", regtest.Image{})
	if err := head(public); err != nil {
		t.Errorf("public image: %v", err)
	}

	noToken := fake(t)
	noToken.Auth, noToken.Username = regtest.AuthBearer, "bob"
	// Like Docker Hub, which hands out a token that then opens nothing.
	uselessToken := fake(t)
	uselessToken.Auth = regtest.AuthBearer
	uselessToken.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "" {
			return false
		}
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	for name, s := range map[string]*regtest.Server{"token refused": noToken, "token useless": uselessToken} {
		if e := wantKind(t, head(s), regclient.KindAuth); !strings.Contains(e.Msg, "helper exploded") {
			t.Errorf("%s: Msg = %q, want the helper's reason", name, e.Msg)
		}
	}
}

func TestHeadDigestUsesGetWhereHeadIsNotSupported(t *testing.T) {
	for _, status := range []int{http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		s := fake(t)
		s.Auth = regtest.AuthBearer
		digest, _ := s.PutImage("app", "1", regtest.Image{})
		s.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodHead {
				return false
			}
			w.WriteHeader(status)
			return true
		}
		got, err := regclient.NewClient(regclient.Options{}).HeadDigest(ctx, ref(t, s.Host()+"/app:1"))
		if err != nil || got != digest {
			t.Errorf("status %d: HeadDigest = %q, %v; want %q", status, got, err, digest)
		}
	}
}

func TestTagListLinkToAnotherSchemeRefused(t *testing.T) {
	w := newInsecureWorld(t) // plain HTTP would be allowed to it
	w.secure.Intercept = func(rw http.ResponseWriter, _ *http.Request) bool {
		rw.Header().Set("Link", `<http://registry.test/v2/app/tags/list?last=1>; rel="next"`)
		_, _ = rw.Write([]byte(`{"tags":["1"]}`))
		return true
	}
	_, _, err := w.client.Tags(ctx, ref(t, "registry.test/app:1"))
	wantKind(t, err, regclient.KindProtocol)
	if got := count(w.secure, "GET", "/tags/list"); got != 1 {
		t.Errorf("%d tag list requests, want 1", got)
	}
}
