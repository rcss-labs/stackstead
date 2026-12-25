package regclient_test

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rcss-labs/stackstead/internal/regclient"
	"github.com/rcss-labs/stackstead/internal/regclient/regtest"
)

// certWorld is a registry whose certificate the system does not trust, with
// verification on. The certificate is valid for example.com.
func certWorld(t *testing.T) (s *regtest.Server, certs string, client *regclient.Client) {
	t.Helper()
	s = fakeTLS(t)
	s.PutImage("app", "1", regtest.Image{})
	transport := dialTo(map[string]*regtest.Server{"example.com": s})
	transport.TLSClientConfig = nil
	certs = t.TempDir()
	return s, certs, regclient.NewClient(regclient.Options{Transport: transport, CertsDir: certs, Credentials: login})
}

func writeCA(t *testing.T, dir, name string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func caOf(s *regtest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
}

func TestPrivateCAIsTrustedForItsRegistryOnly(t *testing.T) {
	s, certs, c := certWorld(t)
	s.Auth, s.Username, s.Password = regtest.AuthBearer, "bob", "fake-password"
	r := ref(t, "example.com:5000/app:1")
	_, err := c.HeadDigest(ctx, r)
	wantKind(t, err, regclient.KindNetwork)

	// The files are read again, so no restart is needed after adding one.
	writeCA(t, filepath.Join(certs, "example.com:5000"), "ca.crt", caOf(s))
	writeCA(t, filepath.Join(certs, "example.com:5000"), "client.cert", []byte("not used"))
	if _, err := c.HeadDigest(ctx, r); err != nil {
		t.Errorf("with the CA file: %v", err)
	}
	for _, other := range []string{"example.com/app:1", "example.com:5001/app:1"} {
		_, err := c.HeadDigest(ctx, ref(t, other))
		wantKind(t, err, regclient.KindNetwork)
	}
}

func TestUnusableCAFilesNameTheDirectory(t *testing.T) {
	s, certs, c := certWorld(t)
	dir := filepath.Join(certs, "example.com")
	check := func(what string) {
		t.Helper()
		_, err := c.HeadDigest(ctx, ref(t, "example.com/app:1"))
		if e := wantKind(t, err, regclient.KindNetwork); !strings.Contains(e.Msg, dir) {
			t.Errorf("%s: Msg = %q, want the directory %s", what, e.Msg, dir)
		}
	}
	writeCA(t, dir, "bad.crt", []byte("not a certificate"))
	check("invalid file")
	if err := os.Remove(filepath.Join(dir, "bad.crt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "unreadable.crt"), 0o755); err != nil {
		t.Fatal(err)
	}
	check("unreadable file")
	if len(s.Requests()) != 0 {
		t.Error("the registry was called")
	}
}

func TestCertsPathCannotLeaveTheDirectory(t *testing.T) {
	s, certs, _ := certWorld(t)
	outside := filepath.Join(certs, "outside")
	writeCA(t, outside, "bad.crt", []byte("not a certificate"))
	c := regclient.NewClient(regclient.Options{CertsDir: filepath.Join(certs, "certs.d")})
	for _, registry := range []string{"../outside", "..", "", "x/../../outside"} {
		_, err := c.HeadDigest(ctx, regclient.Reference{Registry: registry, Repository: "app", Tag: "1"})
		if e := wantKind(t, err, regclient.KindProtocol); strings.Contains(e.Msg, "outside/bad") {
			t.Errorf("registry %q: %v", registry, e)
		}
	}
	if len(s.Requests()) != 0 {
		t.Error("the registry was called")
	}
}

func TestDockerCertsDir(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	for _, tc := range []struct{ goos, socket, xdg, want string }{
		{"linux", "", "", "/etc/docker/certs.d"},
		{"linux", "/var/run/docker.sock", "/cfg", "/etc/docker/certs.d"},
		{"linux", "/run/user/1000/docker.sock", "", "/home/u/.config/docker/certs.d"},
		{"linux", "/run/user/1000/docker.sock", "/cfg", "/cfg/docker/certs.d"},
		{"linux", "/home/u/.docker/desktop/docker.sock", "", "/home/u/.docker/certs.d"},
		{"darwin", "/var/run/docker.sock", "", "/home/u/.docker/certs.d"},
	} {
		t.Setenv("XDG_CONFIG_HOME", tc.xdg)
		if got := regclient.DockerCertsDir(tc.goos, tc.socket); got != tc.want {
			t.Errorf("DockerCertsDir(%q, %q) with XDG_CONFIG_HOME=%q = %q, want %q", tc.goos, tc.socket, tc.xdg, got, tc.want)
		}
	}
}
