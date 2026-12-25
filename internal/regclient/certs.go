package regclient

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	systemCertsDir = "/etc/docker/certs.d"
	maxCAFile      = 1 << 20
)

// DockerCertsDir returns where the daemon behind dockerSocket (a path) looks
// for per-registry certificates: /etc/docker/certs.d, the config home of the
// current user for a rootless daemon, or ~/.docker/certs.d for Docker Desktop
// and macOS (goos "darwin").
func DockerCertsDir(goos, dockerSocket string) string {
	home, _ := os.UserHomeDir()
	switch {
	case home != "" && (goos == "darwin" || strings.Contains(dockerSocket, "/.docker/desktop/")):
		return filepath.Join(home, ".docker", "certs.d")
	case strings.HasPrefix(dockerSocket, "/run/user/") || strings.HasPrefix(dockerSocket, "/var/run/user/"):
		if config := os.Getenv("XDG_CONFIG_HOME"); config != "" {
			return filepath.Join(config, "docker", "certs.d")
		}
		if home != "" {
			return filepath.Join(home, ".config", "docker", "certs.d")
		}
	}
	return systemCertsDir
}

// privateTransport trusts the CA files of one registry.
type privateTransport struct {
	files [sha256.Size]byte // hash of the CA files it was built from
	http  *http.Transport
}

// transportFor returns the transport for requests on behalf of registry, its
// token server included, with the certificates the daemon would accept.
func (c *Client) transportFor(registry string) (http.RoundTripper, error) {
	if c.insecure(registry) {
		return c.unverified, nil
	}
	base, ok := c.opts.Transport.(*http.Transport)
	if !ok || registry == hubRegistry { // Docker reads no files for Docker Hub
		return c.opts.Transport, nil
	}
	dir := filepath.Join(c.opts.CertsDir, registry)
	files, err := readCAFiles(dir)
	if err != nil {
		return nil, &Error{Kind: KindNetwork, Msg: fmt.Sprintf("cannot use the CA certificates in %s: %v", dir, err)}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.private[registry]
	if len(files) == 0 {
		if old != nil {
			old.http.CloseIdleConnections()
			delete(c.private, registry)
		}
		return base, nil
	}
	hash := sha256.Sum256(bytes.Join(files, []byte{0}))
	if old != nil && old.files == hash {
		return old.http, nil
	}
	transport := base.Clone()
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	var roots *x509.CertPool
	if transport.TLSClientConfig.RootCAs != nil {
		roots = transport.TLSClientConfig.RootCAs.Clone()
	} else if roots, err = x509.SystemCertPool(); err != nil {
		return nil, &Error{Kind: KindNetwork, Msg: "cannot load the system's CA certificates"}
	}
	for _, file := range files {
		roots.AppendCertsFromPEM(file)
	}
	transport.TLSClientConfig.RootCAs = roots
	if old != nil {
		old.http.CloseIdleConnections()
	}
	c.private[registry] = &privateTransport{files: hash, http: transport}
	return transport, nil
}

// readCAFiles returns the *.crt files in dir, which may be missing. Unlike the
// daemon it reports a file without a certificate instead of ignoring it.
func readCAFiles(dir string) ([][]byte, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, reason(err)
	}
	var files [][]byte
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".crt" {
			continue
		}
		body, err := readCAFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), reason(err))
		}
		if !x509.NewCertPool().AppendCertsFromPEM(body) {
			return nil, fmt.Errorf("%s holds no PEM certificate", entry.Name())
		}
		files = append(files, body)
	}
	return files, nil
}

func readCAFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, maxCAFile+1))
	if err == nil && len(body) > maxCAFile {
		err = errors.New("file too large")
	}
	return body, err
}

// reason drops the path from a file error; the message names the directory.
func reason(err error) error {
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		return pathError.Err
	}
	return err
}
