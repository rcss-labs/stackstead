package cli

import (
	"context"
	"database/sql"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"time"

	"github.com/rcss-labs/stackstead/internal/config"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/imageupdate"
	"github.com/rcss-labs/stackstead/internal/regclient"
	"github.com/rcss-labs/stackstead/internal/stacks"
	"github.com/rcss-labs/stackstead/internal/state"
)

const registryLookupTimeout = 5 * time.Second

// newImageUpdates wires the image update service to the host's Docker setup:
// its logins, certificate directories and insecure registries.
func newImageUpdates(cfg config.Config, db *sql.DB, dockerEngine *engine.Client, compose stacks.Compose,
	stackSvc *stacks.Service, registry *stacks.Registry, ops *stacks.Ops, cache *state.Cache, logger *slog.Logger) *imageupdate.Service {
	client := regclient.NewClient(regclient.Options{
		Credentials: regclient.NewDockerConfigStore("", nil),
		CertsDir:    regclient.DockerCertsDir(runtime.GOOS, cfg.DockerSocket),
		Insecure: func(name string) bool {
			ctx, cancel := context.WithTimeout(context.Background(), registryLookupTimeout)
			defer cancel()
			daemon, err := dockerEngine.RegistryConfig(ctx)
			if err != nil {
				return false
			}
			return insecureRegistry(daemon, name, func(host string) []net.IP {
				ips, _ := net.DefaultResolver.LookupIP(ctx, "ip", host)
				return ips
			})
		},
	})
	svc := imageupdate.New(imageupdate.Config{
		Store: imageupdate.NewStore(db), Registry: client, Engine: dockerEngine, Compose: compose,
		Stacks: stackSvc, Entries: registry, Ops: ops, Changes: cache.Subscribe, Refresh: cache.Refresh, Log: logger,
	})
	stackSvc.OnRemove(svc.RemoveStack)
	return svc
}

// insecureRegistry reports whether the daemon lists the registry as insecure,
// by name or because its address is in an insecure range.
func insecureRegistry(daemon engine.RegistryConfig, registry string, lookup func(string) []net.IP) bool {
	if slices.Contains(daemon.InsecureHosts, registry) {
		return true
	}
	if len(daemon.InsecureCIDRs) == 0 || registry == "docker.io" {
		return false
	}
	host := registry
	if h, _, err := net.SplitHostPort(registry); err == nil {
		host = h
	}
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		ips = lookup(host)
	}
	return slices.ContainsFunc(ips, func(ip net.IP) bool {
		addr, ok := netip.AddrFromSlice(ip)
		return ok && slices.ContainsFunc(daemon.InsecureCIDRs, func(p netip.Prefix) bool { return p.Contains(addr.Unmap()) })
	})
}
