package config

import (
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Registry names usable in runner.registries / gateway.anonymous: a host
// (optionally host:port), as written in image references. "docker.io" is the
// Docker Hub name for unqualified images like "busybox".
var reRegistry = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$`)

// validate checks the global gateway section.
func (g GatewayConfig) validate() []error {
	var errs []error
	if !g.Enabled {
		if len(g.Anonymous) > 0 {
			errs = append(errs, fmt.Errorf("gateway.anonymous is set but gateway.enabled is false"))
		}
		return errs
	}
	if host, port, err := net.SplitHostPort(g.Listen); err != nil || port == "" || net.ParseIP(host) == nil {
		errs = append(errs, fmt.Errorf("gateway.listen: %q must be ip:port (the runner network's gateway IP, e.g. 10.213.0.1:5500)", g.Listen))
	} else if ip := net.ParseIP(host); ip.IsUnspecified() {
		errs = append(errs, fmt.Errorf("gateway.listen: %q would expose the gateway on every interface; bind the runner network's gateway IP", g.Listen))
	}
	for k, p := range map[string]string{"gateway.control": g.Control, "gateway.dir": g.Dir} {
		if !filepath.IsAbs(p) {
			errs = append(errs, fmt.Errorf("%s: %q must be an absolute path", k, p))
		}
	}
	if g.Storage.Image != "" {
		if !filepath.IsAbs(g.Storage.Image) {
			errs = append(errs, fmt.Errorf("gateway.storage.image: %q must be an absolute path", g.Storage.Image))
		}
		if g.Storage.Cap != "hard" {
			errs = append(errs, fmt.Errorf("gateway.storage.image needs storage.cap: hard"))
		}
	}
	if _, err := ParseSize(g.Storage.Limit); err != nil {
		errs = append(errs, fmt.Errorf("gateway.storage.limit: %w", err))
	}
	switch g.Storage.Cap {
	case "hard", "soft":
	default:
		errs = append(errs, fmt.Errorf("gateway.storage.cap: %q not one of hard|soft", g.Storage.Cap))
	}
	switch g.Eviction.Strategy {
	case "lru", "oldest", "ttl":
	default:
		errs = append(errs, fmt.Errorf("gateway.eviction.strategy: %q not one of lru|oldest|ttl", g.Eviction.Strategy))
	}
	e := g.Eviction
	if e.LowWater <= 0 || e.HighWater > 100 || e.LowWater >= e.HighWater {
		errs = append(errs, fmt.Errorf("gateway.eviction: need 0 < lowWater (%d) < highWater (%d) <= 100", e.LowWater, e.HighWater))
	}
	if e.SweepInterval.Duration < 10e9 {
		errs = append(errs, fmt.Errorf("gateway.eviction.sweepInterval: at least 10s"))
	}
	for _, x := range e.Exclude {
		if _, err := regexp.Compile(x); err != nil {
			errs = append(errs, fmt.Errorf("gateway.eviction.exclude %q: %w", x, err))
		}
	}
	names := make([]string, 0, len(g.Anonymous))
	for r := range g.Anonymous {
		names = append(names, r)
	}
	sort.Strings(names)
	for _, r := range names {
		c := g.Anonymous[r]
		if !reRegistry.MatchString(r) {
			errs = append(errs, fmt.Errorf("gateway.anonymous: %q is not a registry host", r))
		}
		if !filepath.IsAbs(c.UsernameFile) || !filepath.IsAbs(c.PasswordFile) {
			errs = append(errs, fmt.Errorf("gateway.anonymous.%s: usernameFile and passwordFile must be absolute paths", r))
		}
	}
	return errs
}

// checkRegistries validates a profile's runner.registries against the gateway.
func checkRegistries(c *Config, gw GatewayConfig) []error {
	var errs []error
	if len(c.Run.Registries) == 0 {
		return nil
	}
	if !gw.Enabled {
		return []error{fmt.Errorf("runner.registries is set but gateway.enabled is false")}
	}
	if c.Run.RegistryMirror != "" {
		errs = append(errs, fmt.Errorf("runner.registryMirror and runner.registries both set: with the gateway, drop registryMirror"))
	}
	seen := map[string]bool{}
	for _, r := range c.Run.Registries {
		n := strings.ToLower(r)
		if !reRegistry.MatchString(n) {
			errs = append(errs, fmt.Errorf("runner.registries: %q is not a registry host (e.g. docker.io, ghcr.io, 123.dkr.ecr.eu-west-1.amazonaws.com)", r))
		}
		if seen[n] {
			errs = append(errs, fmt.Errorf("runner.registries: %q listed twice", r))
		}
		seen[n] = true
	}
	return errs
}

// ParseSize parses gateway sizes ("50GiB", "512MiB", "10G", "1500"); "" = 0.
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	units := []struct {
		suf string
		mul float64
	}{
		{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10},
		{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"KB", 1e3},
		{"T", 1e12}, {"G", 1e9}, {"M", 1e6}, {"K", 1e3}, {"B", 1},
	}
	for _, u := range units {
		if strings.HasSuffix(s, u.suf) {
			n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, u.suf)), 64)
			if err != nil || n < 0 {
				return 0, fmt.Errorf("bad size %q (use e.g. 50GiB, 512MiB)", s)
			}
			return int64(n * u.mul), nil
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("bad size %q (use e.g. 50GiB, 512MiB)", s)
	}
	return n, nil
}
