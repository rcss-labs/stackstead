package regclient_test

import (
	"strings"
	"testing"

	"github.com/rcss-labs/stackstead/internal/regclient"
)

func TestParseReferenceNormalizes(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for in, want := range map[string]struct {
		ref      regclient.Reference
		str, api string
	}{
		"nginx":                       {regclient.Reference{Registry: "docker.io", Repository: "library/nginx", Tag: "latest"}, "docker.io/library/nginx:latest", "registry-1.docker.io"},
		"nginx:1.27":                  {regclient.Reference{Registry: "docker.io", Repository: "library/nginx", Tag: "1.27"}, "docker.io/library/nginx:1.27", "registry-1.docker.io"},
		"library/nginx":               {regclient.Reference{Registry: "docker.io", Repository: "library/nginx", Tag: "latest"}, "docker.io/library/nginx:latest", "registry-1.docker.io"},
		"index.docker.io/o/r":         {regclient.Reference{Registry: "docker.io", Repository: "o/r", Tag: "latest"}, "docker.io/o/r:latest", "registry-1.docker.io"},
		"ghcr.io/o/r:v1":              {regclient.Reference{Registry: "ghcr.io", Repository: "o/r", Tag: "v1"}, "ghcr.io/o/r:v1", "ghcr.io"},
		"localhost:5000/x":            {regclient.Reference{Registry: "localhost:5000", Repository: "x", Tag: "latest"}, "localhost:5000/x:latest", "localhost:5000"},
		"registry:5000/x@" + digest:   {regclient.Reference{Registry: "registry:5000", Repository: "x", Digest: digest}, "registry:5000/x@" + digest, "registry:5000"},
		"nginx:1.27@" + digest:        {regclient.Reference{Registry: "docker.io", Repository: "library/nginx", Tag: "1.27", Digest: digest}, "docker.io/library/nginx:1.27@" + digest, "registry-1.docker.io"},
		"[::1]:5000/a/b:1":            {regclient.Reference{Registry: "[::1]:5000", Repository: "a/b", Tag: "1"}, "[::1]:5000/a/b:1", "[::1]:5000"},
		"registry-1.docker.io/o/r":    {regclient.Reference{Registry: "registry-1.docker.io", Repository: "o/r", Tag: "latest"}, "registry-1.docker.io/o/r:latest", "registry-1.docker.io"},
		"MyRegistry/app:1":            {regclient.Reference{Registry: "MyRegistry", Repository: "app", Tag: "1"}, "MyRegistry/app:1", "MyRegistry"},
		"Registry.Example.com/x__y:1": {regclient.Reference{Registry: "Registry.Example.com", Repository: "x__y", Tag: "1"}, "Registry.Example.com/x__y:1", "Registry.Example.com"},
	} {
		got, err := regclient.ParseReference(in)
		if err != nil {
			t.Errorf("ParseReference(%q): %v", in, err)
			continue
		}
		if got != want.ref || got.String() != want.str || got.APIHost() != want.api {
			t.Errorf("ParseReference(%q) = %+v, %q, %q; want %+v, %q, %q", in, got, got.String(), got.APIHost(), want.ref, want.str, want.api)
		}
	}
}

func TestParseReferenceRejectsInvalid(t *testing.T) {
	for _, in := range []string{
		"", " nginx", "Nginx", "nginx:", "nginx:a b", "nginx@sha256:abc", "nginx@md5:" + strings.Repeat("a", 32),
		"a//b", "../x", "ghcr.io/../x", "ghcr.io/o/r?x=1", "user@ghcr.io/o/r", "https://ghcr.io/o/r",
		"ghcr.io:port/o/r", "ghcr.io/", "x:" + strings.Repeat("a", 129), "ghcr.io/" + strings.Repeat("a", 300),
		strings.Repeat("a", 64), // an image ID
	} {
		if got, err := regclient.ParseReference(in); err == nil {
			t.Errorf("ParseReference(%q) = %+v, want an error", in, got)
		}
	}
}
