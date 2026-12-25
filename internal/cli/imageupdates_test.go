package cli

import (
	"net"
	"net/netip"
	"testing"

	"github.com/rcss-labs/stackstead/internal/engine"
)

func TestInsecureRegistryFollowsTheDaemon(t *testing.T) {
	cfg := engine.RegistryConfig{
		InsecureHosts: []string{"reg.lan:5000"},
		InsecureCIDRs: []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")},
	}
	lookup := func(host string) []net.IP {
		if host == "nas.lan" {
			return []net.IP{net.ParseIP("10.1.2.3")}
		}
		return nil
	}
	for registry, want := range map[string]bool{
		"reg.lan:5000": true, "reg.lan": false, "10.1.9.9": true, "10.1.9.9:5000": true,
		"nas.lan:5000": true, "10.2.0.1:5000": false, "docker.io": false,
	} {
		if got := insecureRegistry(cfg, registry, lookup); got != want {
			t.Errorf("%s = %v, want %v", registry, got, want)
		}
	}
}
