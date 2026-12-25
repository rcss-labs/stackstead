// Package checkpins tests check-pins.sh against a fake curl, so no test reaches the network.
package checkpins

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type upstream struct{ goVersion, nfpm, govulncheck string }

// run executes the script on a repository root; an empty upstream field makes that request fail.
func run(t *testing.T, root string, up upstream) (string, int) {
	t.Helper()
	bin := t.TempDir()
	fake := `#!/bin/sh
for a; do url=$a; done
case $url in
*go.dev*) [ -n "$GO_V" ] || exit 22; printf '[\n {\n  "version": "go%s",\n  "stable": true\n },\n {\n  "version": "go1.0.1"\n }\n]\n' "$GO_V" ;;
*goreleaser/nfpm*) [ -n "$NFPM_V" ] || exit 22; printf '{\n  "tag_name": "%s",\n  "draft": false\n}\n' "$NFPM_V" ;;
*golang.org/x/vuln*) [ -n "$VULN_V" ] || exit 22; printf '{"Version":"%s","Time":"2026-01-01T00:00:00Z"}' "$VULN_V" ;;
*) exit 22 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "check-pins.sh", root)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GO_V="+up.goVersion, "NFPM_V="+up.nfpm, "VULN_V="+up.govulncheck)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":                   "module x\n\ngo 1.27.5\n",
		"Makefile":                 "GO_RELEASE_MIN ?= 1.27.5\nNFPM_VERSION := v2.49.2\n",
		".github/workflows/ci.yml": "        run: go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

var current = upstream{goVersion: "1.27.5", nfpm: "v2.49.2", govulncheck: "v1.11.0"}

func TestCurrentPinsPass(t *testing.T) {
	if out, code := run(t, fixture(t), current); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestBehindPinsFailByName(t *testing.T) {
	out, code := run(t, fixture(t), upstream{goVersion: "1.28.0", nfpm: "v2.100.0", govulncheck: "v1.11.1"})
	if code != 1 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{
		"go.mod go line is behind: pinned 1.27.5, latest 1.28.0",
		"GO_RELEASE_MIN is behind: pinned 1.27.5, latest 1.28.0",
		"nfpm is behind: pinned v2.49.2, latest v2.100.0",
		"govulncheck is behind: pinned v1.11.0, latest v1.11.1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A check that could not be made must not look like a pass.
func TestUnreachableUpstreamFails(t *testing.T) {
	up := current
	up.nfpm = ""
	if out, code := run(t, fixture(t), up); code != 2 || !strings.Contains(out, "nfpm") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestMissingPinFails(t *testing.T) {
	root := fixture(t)
	if err := os.WriteFile(filepath.Join(root, "Makefile"), []byte("GO_RELEASE_MIN ?= 1.27.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := run(t, root, current); code != 2 || !strings.Contains(out, "nfpm") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// The script must keep finding the pins in the repository's own files.
func TestFindsThePinsOfThisRepository(t *testing.T) {
	if out, code := run(t, "../..", upstream{goVersion: "0.0.1", nfpm: "v0.0.1", govulncheck: "v0.0.1"}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
}
