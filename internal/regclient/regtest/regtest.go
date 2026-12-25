// Package regtest is a fake container registry for tests.
package regtest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Manifest media types served by the fake.
const (
	MediaOCIIndex       = "application/vnd.oci.image.index.v1+json"
	MediaOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	MediaDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	MediaDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

// AuthMode is the challenge the registry answers unauthenticated requests with.
type AuthMode int

const (
	AuthNone AuthMode = iota
	AuthBasic
	AuthBearer
)

// Image describes a single-platform image to publish.
type Image struct {
	OS, Architecture, Variant string
	Created                   time.Time
	Labels                    map[string]string
}

// Request is one entry of the request log.
type Request struct {
	Method, Host, Path string
	Query              url.Values
	Header             http.Header
	Form               url.Values // body of a form POST
}

type document struct {
	mediaType string
	body      []byte
}

// Server is the fake registry. Set the exported fields before the first
// request, or through Configure.
type Server struct {
	*httptest.Server

	Auth AuthMode
	// Username and Password are what Basic auth and the token endpoint accept.
	// With AuthBearer and an empty Username, anonymous token requests succeed.
	Username, Password string
	// IdentityToken is accepted by the token endpoint's refresh_token grant.
	IdentityToken string
	Realm         string // overrides the advertised token URL
	TokenTTL      int    // expires_in of issued tokens; 0 omits it
	OmitDigest    bool   // leave out Docker-Content-Digest
	RetryAfter    string // Retry-After of a 429
	TooMany       bool   // answer every request with 429
	PageSize      int    // tags per page; 0 returns all
	// Intercept, if set, may answer a request itself by returning true.
	Intercept func(w http.ResponseWriter, r *http.Request) bool

	mu        sync.Mutex
	manifests map[string]document // repo + "@" + digest
	tags      map[string]string   // repo + ":" + tag -> digest
	tagList   map[string][]string
	blobs     map[string][]byte // repo + "@" + digest
	tokens    map[string]bool
	log       []Request
}

// New starts a plain-HTTP fake registry. Close it when done.
func New() *Server { return start(httptest.NewServer) }

// NewTLS starts a fake registry over HTTPS with a self-signed certificate.
func NewTLS() *Server { return start(httptest.NewTLSServer) }

func start(serve func(http.Handler) *httptest.Server) *Server {
	s := &Server{
		manifests: map[string]document{},
		tags:      map[string]string{},
		tagList:   map[string][]string{},
		blobs:     map[string][]byte{},
		tokens:    map[string]bool{},
	}
	s.Server = serve(http.HandlerFunc(s.handle))
	return s
}

// Host is the registry name to use in image references.
func (s *Server) Host() string {
	u, _ := url.Parse(s.URL)
	return u.Host
}

// Configure changes exported fields while requests may be in flight.
func (s *Server) Configure(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// Digest returns the sha256 digest of body.
func Digest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PutBlob stores body in repo and returns its digest.
func (s *Server) PutBlob(repo string, body []byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	digest := Digest(body)
	s.blobs[repo+"@"+digest] = body
	return digest
}

// PutManifest stores a manifest and returns its digest. A non-empty tag points
// at it and is added to the tag list.
func (s *Server) PutManifest(repo, tag, mediaType string, body []byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	digest := Digest(body)
	s.manifests[repo+"@"+digest] = document{mediaType, body}
	if tag != "" {
		s.tags[repo+":"+tag] = digest
		if !slices.Contains(s.tagList[repo], tag) {
			s.tagList[repo] = append(s.tagList[repo], tag)
		}
	}
	return digest
}

// PutImage publishes a single-platform image and returns the manifest and
// config digests.
func (s *Server) PutImage(repo, tag string, img Image) (manifest, config string) {
	cfg := map[string]any{
		"os": img.OS, "architecture": img.Architecture,
		"config": map[string]any{"Labels": img.Labels},
	}
	if img.Variant != "" {
		cfg["variant"] = img.Variant // also keeps the digests of variants apart
	}
	if !img.Created.IsZero() {
		cfg["created"] = img.Created.UTC().Format(time.RFC3339Nano)
	}
	body, _ := json.Marshal(cfg)
	config = s.PutBlob(repo, body)
	body, _ = json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     MediaOCIManifest,
		"config":        map[string]any{"digest": config, "size": len(body)},
	})
	return s.PutManifest(repo, tag, MediaOCIManifest, body), config
}

// PutIndex publishes a multi-platform index of images. It returns the index
// digest and the manifest digest of each image, in order.
func (s *Server) PutIndex(repo, tag string, images ...Image) (index string, manifests []string) {
	var entries []map[string]any
	for _, img := range images {
		digest, _ := s.PutImage(repo, "", img)
		manifests = append(manifests, digest)
		entries = append(entries, map[string]any{
			"mediaType": MediaOCIManifest,
			"digest":    digest,
			"platform":  map[string]string{"os": img.OS, "architecture": img.Architecture, "variant": img.Variant},
		})
	}
	body, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": MediaOCIIndex, "manifests": entries})
	return s.PutManifest(repo, tag, MediaOCIIndex, body), manifests
}

// SetTags replaces the tag list of repo.
func (s *Server) SetTags(repo string, tags ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tagList[repo] = tags
}

// Requests returns the log of requests received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	entry := Request{Method: r.Method, Host: r.Host, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone()}
	if r.Method == http.MethodPost && r.ParseForm() == nil {
		entry.Form = r.PostForm
	}
	s.mu.Lock()
	s.log = append(s.log, entry)
	intercept := s.Intercept
	s.mu.Unlock()
	if intercept != nil && intercept(w, r) {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.TooMany:
		if s.RetryAfter != "" {
			w.Header().Set("Retry-After", s.RetryAfter)
		}
		fail(w, http.StatusTooManyRequests, "TOOMANYREQUESTS")
	case r.URL.Path == "/token":
		s.token(w, r)
	case !s.authorized(r):
		s.challenge(w, r)
	default:
		s.serve(w, r)
	}
}

func (s *Server) authorized(r *http.Request) bool {
	switch s.Auth {
	case AuthBasic:
		user, pass, ok := r.BasicAuth()
		return ok && user == s.Username && pass == s.Password
	case AuthBearer:
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		return ok && s.tokens[token]
	default:
		return true
	}
}

func (s *Server) challenge(w http.ResponseWriter, r *http.Request) {
	if s.Auth == AuthBasic {
		w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
	} else {
		realm := s.Realm
		if realm == "" {
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			realm = scheme + "://" + r.Host + "/token"
		}
		repo := repository(r.URL.Path)
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q,service="fake",scope="repository:%s:pull"`, realm, repo))
	}
	fail(w, http.StatusUnauthorized, "UNAUTHORIZED")
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if s.IdentityToken == "" || r.PostFormValue("grant_type") != "refresh_token" || r.PostFormValue("refresh_token") != s.IdentityToken {
			fail(w, http.StatusUnauthorized, "UNAUTHORIZED")
			return
		}
	} else if header := r.Header.Get("Authorization"); header != "" || s.Username != "" {
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte(s.Username+":"+s.Password))
		if header != want {
			fail(w, http.StatusUnauthorized, "UNAUTHORIZED")
			return
		}
	}
	token := "fake-token-" + strconv.Itoa(len(s.tokens)+1)
	s.tokens[token] = true
	reply := map[string]any{"token": token, "access_token": token}
	if s.TokenTTL > 0 {
		reply["expires_in"] = s.TokenTTL
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

func repository(path string) string {
	rest := strings.TrimPrefix(path, "/v2/")
	for _, marker := range []string{"/manifests/", "/blobs/", "/tags/list"} {
		if i := strings.LastIndex(rest, marker); i >= 0 {
			return rest[:i]
		}
	}
	return rest
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	repo := repository(r.URL.Path)
	rest := strings.TrimPrefix(r.URL.Path, "/v2/"+repo)
	if ref, ok := strings.CutPrefix(rest, "/manifests/"); ok {
		digest := ref
		if !strings.Contains(ref, ":") {
			digest = s.tags[repo+":"+ref]
		}
		doc, found := s.manifests[repo+"@"+digest]
		if !found {
			fail(w, http.StatusNotFound, "MANIFEST_UNKNOWN")
			return
		}
		w.Header().Set("Content-Type", doc.mediaType)
		w.Header().Set("Content-Length", strconv.Itoa(len(doc.body)))
		if !s.OmitDigest {
			w.Header().Set("Docker-Content-Digest", digest)
		}
		if r.Method != http.MethodHead {
			_, _ = w.Write(doc.body)
		}
		return
	}
	if digest, ok := strings.CutPrefix(rest, "/blobs/"); ok {
		body, found := s.blobs[repo+"@"+digest]
		if !found {
			fail(w, http.StatusNotFound, "BLOB_UNKNOWN")
			return
		}
		_, _ = w.Write(body)
		return
	}
	if rest == "/tags/list" {
		s.listTags(w, r, repo)
		return
	}
	fail(w, http.StatusNotFound, "NOT_FOUND")
}

func (s *Server) listTags(w http.ResponseWriter, r *http.Request, repo string) {
	tags, found := s.tagList[repo]
	if !found {
		fail(w, http.StatusNotFound, "NAME_UNKNOWN")
		return
	}
	from, _ := strconv.Atoi(r.URL.Query().Get("last"))
	to := len(tags)
	if s.PageSize > 0 && from+s.PageSize < to {
		to = from + s.PageSize
		w.Header().Set("Link", fmt.Sprintf(`</v2/%s/tags/list?n=%d&last=%d>; rel="next"`, repo, s.PageSize, to))
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": tags[min(from, to):to]})
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": code}}})
}
