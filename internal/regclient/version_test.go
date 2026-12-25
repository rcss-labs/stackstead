package regclient_test

import (
	"testing"

	"github.com/rcss-labs/stackstead/internal/regclient"
)

func TestParseVersionTag(t *testing.T) {
	for in, want := range map[string]regclient.Version{
		"16":             {Shape: regclient.TagShape{Parts: 1}, Nums: [3]int{16}},
		"1.27":           {Shape: regclient.TagShape{Parts: 2}, Nums: [3]int{1, 27}},
		"v1.27.3-alpine": {Shape: regclient.TagShape{VPrefix: true, Parts: 3, Suffix: "alpine"}, Nums: [3]int{1, 27, 3}},
		"1.2-rc1-slim":   {Shape: regclient.TagShape{Parts: 2, Suffix: "rc1-slim"}, Nums: [3]int{1, 2}},
	} {
		got, ok := regclient.ParseVersionTag(in)
		if !ok || got != want {
			t.Errorf("ParseVersionTag(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "latest", "bookworm", "v", "1.2.3.4", "1.", "1.2-", "-1", "1_2", "V1", "99999999999999999999"} {
		if got, ok := regclient.ParseVersionTag(in); ok {
			t.Errorf("ParseVersionTag(%q) = %+v, want not a version", in, got)
		}
	}
}

func TestNewerTags(t *testing.T) {
	tags := []string{
		"latest", "1.27.3", "1.27.4", "1.27.10", "1.28.0", "1.28.2", "2.0.1", "1.29.0-rc1",
		"v1.30.0", "1.30", "3", "1.27.9-alpine", "1.31.0-alpine", "1.26.9", "2.1", "17", "v2.0.0",
	}
	for current, want := range map[string]regclient.Newer{
		"1.27.3":        {Patch: "1.27.10", Minor: "1.28.2", Major: "2.0.1"},
		"1.27.3-alpine": {Patch: "1.27.9-alpine", Minor: "1.31.0-alpine", Major: "1.31.0-alpine"},
		"v1.0.0":        {Minor: "v1.30.0", Major: "v2.0.0"},
		"1.27":          {Minor: "1.30", Major: "2.1"},
		"3":             {Major: "17"},
		"2.0.1":         {},
		"1.0-slim":      {},
	} {
		v, ok := regclient.ParseVersionTag(current)
		if !ok {
			t.Fatalf("%q is not a version", current)
		}
		if got := regclient.NewerTags(v, tags); got != want {
			t.Errorf("NewerTags(%q) = %+v, want %+v", current, got, want)
		}
	}
}
