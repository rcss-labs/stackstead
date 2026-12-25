package regclient_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/regclient"
)

func configDir(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func auth(user, pass string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
}

func TestDockerConfigLookupOrder(t *testing.T) {
	var calls []string
	helpers := regclient.HelperRunner(func(_ context.Context, helper, serverURL string) ([]byte, error) {
		calls = append(calls, helper+" "+serverURL)
		return fmt.Appendf(nil, `{"ServerURL":%q,"Username":"from-%s","Secret":"fake-secret"}`, serverURL, helper), nil
	})
	dir := configDir(t, `{
		"auths": {"registry.test": {"auth": "`+auth("file", "fake-password")+`"}, "https://index.docker.io/v1/": {}},
		"credsStore": "desktop",
		"credHelpers": {"ghcr.io": "gh", "https://index.docker.io/v1/": "hub"}
	}`)
	store := regclient.NewDockerConfigStore(dir, helpers)
	for host, want := range map[string]struct{ user, call string }{
		"ghcr.io":       {"from-gh", "gh ghcr.io"},
		"docker.io":     {"from-hub", "hub https://index.docker.io/v1/"},
		"registry.test": {"from-desktop", "desktop registry.test"},
	} {
		calls = nil
		creds, ok, err := store.Get(ctx, host)
		if err != nil || !ok || creds.Username != want.user || creds.Password != "fake-secret" || len(calls) != 1 || calls[0] != want.call {
			t.Errorf("Get(%s): user %q, %v, %v, calls %v; want %+v", host, creds.Username, ok, err, calls, want)
		}
	}
}

func TestDockerConfigAuths(t *testing.T) {
	store := regclient.NewDockerConfigStore(configDir(t, `{"auths": {
		"https://index.docker.io/v1/": {"auth": "`+auth("hubuser", "pa:ss")+`"},
		"https://registry.test:5000/v2/": {"auth": "`+auth("url", "fake-password")+`"},
		"ghcr.io": {"auth": "`+auth("00000000", "")+`", "identitytoken": "fake-identity"},
		"empty.test": {}
	}}`), nil)
	for host, want := range map[string]regclient.Credentials{
		"docker.io":          {Username: "hubuser", Password: "pa:ss"},
		"registry.test:5000": {Username: "url", Password: "fake-password"},
		"ghcr.io":            {Username: "00000000", IdentityToken: "fake-identity"},
		"empty.test":         {},
		"other.test":         {},
		"registry.test":      {},
	} {
		got, ok, err := store.Get(ctx, host)
		if err != nil || got != want || ok != (want != regclient.Credentials{}) {
			t.Errorf("Get(%s) = user %q, %v, %v", host, got.Username, ok, err)
		}
	}
}

func TestDockerConfigLocationAndReload(t *testing.T) {
	entry := func(user string) string {
		return `{"auths":{"registry.test":{"auth":"` + auth(user, "fake-password") + `"}}}`
	}
	user := func(store regclient.CredentialStore) string {
		t.Helper()
		creds, _, err := store.Get(ctx, "registry.test")
		if err != nil {
			t.Fatal(err)
		}
		return creds.Username
	}
	env := configDir(t, entry("env"))
	t.Setenv("DOCKER_CONFIG", env)
	store := regclient.NewDockerConfigStore("", nil)
	if got := user(store); got != "env" {
		t.Errorf("DOCKER_CONFIG: %q", got)
	}
	if err := os.WriteFile(filepath.Join(env, "config.json"), []byte(entry("new")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := user(store); got != "new" {
		t.Errorf("after a new login: %q", got)
	}

	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".docker"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".docker", "config.json"), []byte(entry("home")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", "")
	t.Setenv("HOME", home)
	if got := user(regclient.NewDockerConfigStore("", nil)); got != "home" {
		t.Errorf("home: %q", got)
	}
	if got := user(regclient.NewDockerConfigStore(t.TempDir(), nil)); got != "" {
		t.Errorf("no config: %q", got)
	}
}

func TestDockerConfigBadFileErrorHidesContent(t *testing.T) {
	store := regclient.NewDockerConfigStore(configDir(t, `{"auths": {"r": {"auth": "fake-password`), nil)
	_, _, err := store.Get(ctx, "r")
	if err == nil || strings.Contains(err.Error(), "fake-password") {
		t.Errorf("error = %v", err)
	}
	store = regclient.NewDockerConfigStore(configDir(t, `{"auths": {"r": {"auth": "fake-password!"}}}`), nil)
	_, _, err = store.Get(ctx, "r")
	if err == nil || strings.Contains(err.Error(), "fake-password") {
		t.Errorf("error = %v", err)
	}
}

// installHelper puts a shell script on PATH as docker-credential-<name>.
func installHelper(t *testing.T, name, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker-credential-"+name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func helperStore(t *testing.T, name string) regclient.CredentialStore {
	t.Helper()
	config, err := json.Marshal(map[string]string{"credsStore": name})
	if err != nil {
		t.Fatal(err)
	}
	return regclient.NewDockerConfigStore(configDir(t, string(config)), nil)
}

func TestHelperRunsWithServerOnStdin(t *testing.T) {
	installHelper(t, "fake", `[ "$*" = get ] || exit 2
read -r server
printf '{"ServerURL":"%s","Username":"<token>","Secret":"tok-%s"}' "$server" "$server"
`)
	creds, ok, err := helperStore(t, "fake").Get(ctx, "registry.test")
	if err != nil || !ok || creds != (regclient.Credentials{IdentityToken: "tok-registry.test"}) {
		t.Errorf("Get = %v, %v, identity %q", ok, err, creds.IdentityToken)
	}
}

func TestHelperNameValidatedAndNoShell(t *testing.T) {
	ran := func(context.Context, string, string) ([]byte, error) {
		t.Error("helper run")
		return nil, errors.New("run")
	}
	for _, name := range []string{"../evil", "a/b", "x;id", "x y", "$(id)", "-x", "Upper", "a.b"} {
		config, _ := json.Marshal(map[string]any{"credHelpers": map[string]string{"r": name}})
		_, ok, err := regclient.NewDockerConfigStore(configDir(t, string(config)), ran).Get(ctx, "r")
		if err == nil || ok {
			t.Errorf("helper name %q accepted", name)
		}
	}
}

func TestHelperNotFoundMeansAnonymous(t *testing.T) {
	installHelper(t, "none", "echo 'credentials not found in native keychain'\nexit 1\n")
	creds, ok, err := helperStore(t, "none").Get(ctx, "registry.test")
	if err != nil || ok || creds != (regclient.Credentials{}) {
		t.Errorf("Get = %v, %v", ok, err)
	}
}

func TestHelperFailureReportsStderrNotStdout(t *testing.T) {
	installHelper(t, "broken", "echo fake-secret\necho 'keychain is locked' >&2\necho second-line >&2\nexit 1\n")
	_, _, err := helperStore(t, "broken").Get(ctx, "registry.test")
	if err == nil || !strings.Contains(err.Error(), "keychain is locked") ||
		strings.Contains(err.Error(), "fake-secret") || strings.Contains(err.Error(), "second-line") {
		t.Errorf("error = %v", err)
	}
}

func TestHelperOutputCappedAndUnparsableHidden(t *testing.T) {
	installHelper(t, "big", "head -c 70000 /dev/zero | tr '\\0' a\n")
	if _, _, err := helperStore(t, "big").Get(ctx, "r"); err == nil || !strings.Contains(err.Error(), "too much") {
		t.Errorf("error = %v", err)
	}
	installHelper(t, "junk", "echo fake-secret\n")
	if _, _, err := helperStore(t, "junk").Get(ctx, "r"); err == nil || strings.Contains(err.Error(), "fake-secret") {
		t.Errorf("error = %v", err)
	}
	if _, _, err := helperStore(t, "absent").Get(ctx, "r"); err == nil {
		t.Error("missing helper accepted")
	}
}

func TestHelperIsStoppedWithContext(t *testing.T) {
	installHelper(t, "slow", "sleep 30\n")
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := helperStore(t, "slow").Get(short, "r"); err == nil {
		t.Error("no error")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}

func TestCredentialsNeverFormatted(t *testing.T) {
	c := regclient.Credentials{Username: "fake-user", Password: "fake-password", IdentityToken: "fake-identity"}
	encoded, _ := json.Marshal(c)
	out := fmt.Sprintf("%v %+v %#v %s %v %s", c, c, c, c, &c, encoded)
	if strings.Contains(out, "fake-") {
		t.Errorf("credentials leak: %s", out)
	}
}

func TestEmptyCredHelperTurnsTheDefaultStoreOff(t *testing.T) {
	run := func(context.Context, string, string) ([]byte, error) {
		t.Error("helper run")
		return nil, errors.New("run")
	}
	store := regclient.NewDockerConfigStore(configDir(t, `{
		"auths": {"registry.test": {"auth": "`+auth("file", "fake-password")+`"}},
		"credsStore": "desktop",
		"credHelpers": {"registry.test": ""}
	}`), run)
	creds, ok, err := store.Get(ctx, "registry.test")
	if err != nil || !ok || creds.Username != "file" {
		t.Errorf("Get = user %q, %v, %v; want the auths entry", creds.Username, ok, err)
	}
}

func TestHubLoginOnlyUnderDockersKey(t *testing.T) {
	for _, key := range []string{"docker.io", "index.docker.io", "https://registry-1.docker.io", "https://index.docker.io/v1/access-token"} {
		store := regclient.NewDockerConfigStore(configDir(t, `{"auths": {"`+key+`": {"auth": "`+auth("stale", "fake-password")+`"}}}`), nil)
		if creds, ok, err := store.Get(ctx, "docker.io"); err != nil || ok {
			t.Errorf("key %q: user %q, %v, %v; docker does not use it for Docker Hub", key, creds.Username, ok, err)
		}
	}
}

func TestEmptyDockerConfigFileMeansAnonymous(t *testing.T) {
	_, ok, err := regclient.NewDockerConfigStore(configDir(t, ""), nil).Get(ctx, "registry.test")
	if err != nil || ok {
		t.Errorf("Get = %v, %v", ok, err)
	}
}
