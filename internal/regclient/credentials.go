package regclient

import "context"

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
// and returns its stdout.
type HelperRunner func(ctx context.Context, helper, serverURL string) ([]byte, error)

// NewDockerConfigStore reads config.json in configDir on every Get. An empty
// configDir means $DOCKER_CONFIG, else ~/.docker. A nil exec runs helpers from
// PATH without a shell.
func NewDockerConfigStore(configDir string, exec HelperRunner) CredentialStore {
	return &dockerConfigStore{dir: configDir, run: exec}
}

type dockerConfigStore struct {
	dir string
	run HelperRunner
}

func (s *dockerConfigStore) Get(ctx context.Context, registryHost string) (Credentials, bool, error) {
	return Credentials{}, false, errNotImplemented
}
