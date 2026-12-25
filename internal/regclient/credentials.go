package regclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	hubServerURL       = "https://index.docker.io/v1/"
	maxDockerConfig    = 4 << 20
	maxHelperOutput    = 64 << 10
	maxHelperMessage   = 200
	helperTimeout      = 10 * time.Second
	helperNotFoundText = "credentials not found"
)

var helperNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// Credentials authenticate to one registry. They are never logged or
// serialized; formatting them prints a placeholder.
type Credentials struct {
	Username      string `json:"-"`
	Password      string `json:"-"`
	IdentityToken string `json:"-"`
}

// String and GoString hide the secret fields from fmt.
func (c Credentials) String() string   { return "regclient.Credentials{redacted}" }
func (c Credentials) GoString() string { return c.String() }

// CredentialStore looks up credentials for a registry. registryHost is
// Reference.Registry ("docker.io", "ghcr.io", "host:5000"). ok is false when
// the registry is to be used anonymously.
type CredentialStore interface {
	Get(ctx context.Context, registryHost string) (Credentials, bool, error)
}

// HelperRunner runs "docker-credential-<helper> get" with serverURL on stdin
// and returns its stdout. On failure it still returns stdout, where helpers
// report missing credentials; the error must not contain stdout.
type HelperRunner func(ctx context.Context, helper, serverURL string) ([]byte, error)

// NewDockerConfigStore reads config.json in configDir on every Get. An empty
// configDir means $DOCKER_CONFIG, else ~/.docker. A nil exec runs helpers from
// PATH without a shell.
func NewDockerConfigStore(configDir string, exec HelperRunner) CredentialStore {
	if exec == nil {
		exec = runHelper
	}
	return &dockerConfigStore{dir: configDir, run: exec}
}

type dockerConfigStore struct {
	dir string
	run HelperRunner
}

type dockerConfig struct {
	Auths       map[string]authEntry `json:"auths"`
	CredsStore  string               `json:"credsStore"`
	CredHelpers map[string]string    `json:"credHelpers"`
}

type authEntry struct {
	Auth          string `json:"auth"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	IdentityToken string `json:"identitytoken"`
}

// Get follows Docker's order: credHelpers, then credsStore, then auths.
func (s *dockerConfigStore) Get(ctx context.Context, registryHost string) (Credentials, bool, error) {
	config, err := s.load()
	if err != nil {
		return Credentials{}, false, err
	}
	server := registryHost
	if registryHost == hubRegistry {
		server = hubServerURL
	}
	helper, listed := config.CredHelpers[server]
	if !listed { // an empty name selects the auths section
		helper = config.CredsStore
	}
	if helper != "" {
		return s.fromHelper(ctx, helper, server)
	}
	entry, ok := config.entry(server)
	if !ok {
		return Credentials{}, false, nil
	}
	creds := Credentials{Username: entry.Username, Password: entry.Password, IdentityToken: entry.IdentityToken}
	if entry.Auth != "" {
		decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
		user, pass, found := strings.Cut(string(decoded), ":")
		if err != nil || !found {
			return Credentials{}, false, fmt.Errorf("the docker config entry for %s is not valid", registryHost)
		}
		creds.Username, creds.Password = user, strings.TrimRight(pass, "\x00")
	}
	return creds, creds != Credentials{}, nil
}

// load reads the config file; a missing one is empty. Parse errors do not
// repeat the content.
func (s *dockerConfigStore) load() (dockerConfig, error) {
	var config dockerConfig
	dir := s.dir
	if dir == "" {
		dir = os.Getenv("DOCKER_CONFIG")
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return config, nil
		}
		dir = filepath.Join(home, ".docker")
	}
	path := filepath.Join(dir, "config.json")
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return config, nil
	}
	if err != nil {
		return config, fmt.Errorf("cannot read the docker config: %w", err)
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, maxDockerConfig+1))
	if err == nil && len(bytes.TrimSpace(body)) == 0 {
		return config, nil // as Docker does
	}
	if err != nil || len(body) > maxDockerConfig || json.Unmarshal(body, &config) != nil {
		return dockerConfig{}, fmt.Errorf("cannot read the docker config %s: not a valid config file", path)
	}
	return config, nil
}

// entry finds the auths entry for server, also under a legacy key written as a
// URL. Docker Hub's own key is a URL, so it only matches exactly, as in Docker.
func (c dockerConfig) entry(server string) (authEntry, bool) {
	if e, ok := c.Auths[server]; ok {
		return e, true
	}
	for key, e := range c.Auths {
		_, host, found := strings.Cut(key, "://")
		if !found {
			host = key
		}
		host, _, _ = strings.Cut(host, "/")
		if host == server {
			return e, true
		}
	}
	return authEntry{}, false
}

func (s *dockerConfigStore) fromHelper(ctx context.Context, helper, server string) (Credentials, bool, error) {
	if !helperNamePattern.MatchString(helper) {
		return Credentials{}, false, fmt.Errorf("invalid credential helper name %q", helper)
	}
	ctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	out, err := s.run(ctx, helper, server)
	if err != nil {
		if bytes.Contains(out, []byte(helperNotFoundText)) || strings.Contains(err.Error(), helperNotFoundText) {
			return Credentials{}, false, nil
		}
		return Credentials{}, false, fmt.Errorf("credential helper docker-credential-%s failed: %w", helper, err)
	}
	var reply struct{ Username, Secret string }
	if len(out) > maxHelperOutput || json.Unmarshal(out, &reply) != nil {
		return Credentials{}, false, fmt.Errorf("credential helper docker-credential-%s gave an unreadable answer", helper)
	}
	creds := Credentials{Username: reply.Username, Password: reply.Secret}
	if reply.Username == "<token>" {
		creds = Credentials{IdentityToken: reply.Secret}
	}
	return creds, reply.Secret != "", nil
}

// cappedBuffer keeps the first max bytes and remembers that more came. The
// buffer is not embedded: its ReadFrom would bypass the cap.
type cappedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.max - b.buf.Len(); n > room {
		p, b.overflow = p[:room], true
	}
	b.buf.Write(p)
	return n, nil
}

func runHelper(ctx context.Context, helper, serverURL string) ([]byte, error) {
	path, err := exec.LookPath("docker-credential-" + helper)
	if err != nil {
		return nil, errors.New("not found on PATH")
	}
	stdout := &cappedBuffer{max: maxHelperOutput}
	stderr := &cappedBuffer{max: maxHelperMessage}
	cmd := exec.CommandContext(ctx, path, "get")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(serverURL), stdout, stderr
	cmd.WaitDelay = time.Second // a helper's children may hold the pipes open
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("did not finish: %w", ctx.Err())
	case err != nil:
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.buf.String()), "\n")
		if line == "" {
			line = err.Error()
		}
		return stdout.buf.Bytes(), errors.New(line)
	case stdout.overflow:
		return nil, errors.New("printed too much")
	}
	return stdout.buf.Bytes(), nil
}
