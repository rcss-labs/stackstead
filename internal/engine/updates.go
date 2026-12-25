package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"time"
)

// HealthConfig is the timing of a container's healthcheck. The test command is
// deliberately absent: it can embed secrets. Zero means Docker's default.
type HealthConfig struct {
	Interval, Timeout, StartPeriod time.Duration
	Retries                        int
}

type apiHealthConfig struct {
	Test                           []string
	Interval, Timeout, StartPeriod time.Duration // the API reports nanoseconds
	Retries                        int
}

func (h *apiHealthConfig) toHealthConfig() *HealthConfig {
	if h == nil || len(h.Test) == 0 || h.Test[0] == "NONE" {
		return nil
	}
	return &HealthConfig{Interval: h.Interval, Timeout: h.Timeout, StartPeriod: h.StartPeriod, Retries: h.Retries}
}

// RegistryConfig is how the daemon treats registries, plus the platform it
// runs images on ("linux/arm64/v8").
type RegistryConfig struct {
	InsecureHosts []string
	InsecureCIDRs []netip.Prefix
	Platform      string
}

const registryConfigTTL = 5 * time.Minute

// RegistryConfig reads the registry settings from /info, cached for 5 minutes.
func (c *Client) RegistryConfig(ctx context.Context) (RegistryConfig, error) {
	c.mu.Lock()
	if c.registry != nil && time.Since(c.registryAt) < registryConfigTTL {
		cfg := *c.registry
		c.mu.Unlock()
		return cfg, nil
	}
	c.mu.Unlock()
	body, err := c.get(ctx, "/info")
	if err != nil {
		return RegistryConfig{}, err
	}
	var raw struct {
		OSType, Architecture string
		RegistryConfig       struct {
			InsecureRegistryCIDRs []string
			IndexConfigs          map[string]struct{ Secure bool }
		}
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return RegistryConfig{}, fmt.Errorf("decode info: %w", err)
	}
	cfg := RegistryConfig{Platform: platformName(raw.OSType, raw.Architecture)}
	for host, index := range raw.RegistryConfig.IndexConfigs {
		if !index.Secure {
			cfg.InsecureHosts = append(cfg.InsecureHosts, host)
		}
	}
	slices.Sort(cfg.InsecureHosts)
	for _, s := range raw.RegistryConfig.InsecureRegistryCIDRs {
		if p, err := netip.ParsePrefix(s); err == nil {
			cfg.InsecureCIDRs = append(cfg.InsecureCIDRs, p)
		}
	}
	c.mu.Lock()
	c.registry, c.registryAt = &cfg, time.Now()
	c.mu.Unlock()
	return cfg, nil
}

// platformName turns /info's uname-style architecture into the name image
// manifests use.
func platformName(os, arch string) string {
	if os == "" {
		os = "linux"
	}
	switch arch {
	case "x86_64", "amd64":
		arch = "amd64"
	case "aarch64", "arm64":
		arch = "arm64/v8"
	case "armv7l", "armhf":
		arch = "arm/v7"
	case "armv6l":
		arch = "arm/v6"
	case "i386", "i686":
		arch = "386"
	}
	return os + "/" + arch
}
