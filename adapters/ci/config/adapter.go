package config

// Adapter-side helpers on gha-scaleset's config (the rest of this package
// is ported verbatim): what the adapter's app and main read from a resolved
// profile.

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/hostsvc"
	"github.com/bigbadbyte/runbox/adapters/ci/netfw"
)

// UsesCache reports whether runners pull runner.registries through the cache.
func (c *Config) UsesCache() bool { return c.RegistryCache.Enabled && len(c.Run.Registries) > 0 }

// UsesForwarder reports whether runners resolve through the DNS forwarder
// (runner.dns.use, "auto" already resolved at load).
func (c *Config) UsesForwarder() bool { return c.DNS.Enabled && c.Run.UsesForwarder() }

// Endpoints are the host services' addresses on one runner network.
type Endpoints struct {
	Cache netip.AddrPort // invalid = runners don't use the registry cache
	DNS   netip.AddrPort // invalid = runners don't use the forwarder
}

// Endpoints resolves the listen addresses against the runner network's
// gateway gw. An explicit address must be gw: runners reach the host only
// there (gha-scaleset checkRunnerEndpoints).
func (c *Config) Endpoints(gw netip.Addr) (Endpoints, error) {
	var e Endpoints
	var err error
	if c.UsesCache() {
		if e.Cache, err = onGateway(c.RegistryCache.ListenSpec(), gw); err != nil {
			return e, fmt.Errorf("registryCache.listen %s: runners can only reach the cache on the bridge IP %s; set registryCache.listen: auto or %s:<port>",
				e.Cache, gw, gw)
		}
	}
	if c.UsesForwarder() {
		if e.DNS, err = onGateway(c.DNS.ListenSpec(), gw); err != nil {
			return e, fmt.Errorf("dns.listen %s: runners can only reach the DNS forwarder on the bridge IP %s; set dns.listen: auto or %s:53 (or runner.dns.use: host)",
				e.DNS, gw, gw)
		}
	}
	return e, nil
}

func onGateway(l ListenSpec, gw netip.Addr) (netip.AddrPort, error) {
	ap, err := netip.ParseAddrPort(l.Resolve(gw))
	if err == nil && ap.Addr() != gw {
		err = fmt.Errorf("not on the gateway")
	}
	return ap, err
}

// HostPorts are the gateway ports the runner firewall opens: the cache
// (tcp) and the forwarder (tcp and udp).
func (e Endpoints) HostPorts() []netfw.HostPort {
	var out []netfw.HostPort
	if e.Cache.IsValid() {
		out = netfw.TCP(int(e.Cache.Port()))
	}
	if e.DNS.IsValid() {
		n := int(e.DNS.Port())
		out = append(out, netfw.HostPort{Port: n, Proto: "tcp"}, netfw.HostPort{Port: n, Proto: "udp"})
	}
	return out
}

// CacheURL is what runners use to reach the cache ("" = none).
func (e Endpoints) CacheURL() string {
	if !e.Cache.IsValid() {
		return ""
	}
	return "http://" + e.Cache.String()
}

// RunnerDNS is the runners' resolver list: the forwarder, then (fallback)
// hostDNS; nil without the forwarder (the engine's default).
func (c *Config) RunnerDNS(e Endpoints, hostDNS []netip.Addr) []string {
	if !e.DNS.IsValid() {
		return nil
	}
	out := []string{e.DNS.Addr().String()}
	if c.Run.DNS.Fallback {
		for _, ip := range hostDNS {
			out = append(out, ip.String())
		}
	}
	return out
}

// Registries are runner.registries in the cache's spelling.
func (c *Config) Registries() []string {
	out := make([]string, 0, len(c.Run.Registries))
	for _, r := range c.Run.Registries {
		out = append(out, hostsvc.NormRegistry(r))
	}
	return out
}

// Announce lists the services told where to listen (control socket ->
// address), with the runner subnet.
func (c *Config) Announce(e Endpoints, subnet netip.Prefix) map[string]hostsvc.Listen {
	out := map[string]hostsvc.Listen{}
	sub := ""
	if subnet.IsValid() {
		sub = subnet.String()
	}
	if e.Cache.IsValid() {
		out[c.RegistryCache.Control] = hostsvc.Listen{Addr: e.Cache.String(), Subnet: sub}
	}
	if e.DNS.IsValid() {
		out[c.DNS.Control] = hostsvc.Listen{Addr: e.DNS.String(), Subnet: sub}
	}
	return out
}

// PoolSpec is the CI pool's spec (gha-scaleset profile.go): the App key was
// read at load (finalize).
func (c *Config) PoolSpec(profile, version string) ci.PoolSpec {
	return ci.PoolSpec{
		Profile: profile, Name: c.Name, Labels: c.AllLabels(), MaxRunners: c.MaxRunners,
		Group: c.RunnerGroup, URL: c.URL, Version: version,
		Credentials: c.credentials(),
		Capacity:    ci.Capacity{CPUs: c.Run.Resources.Max.CPUs, MemoryMB: c.Run.Resources.Max.MemoryMB, DiskMB: c.Run.Resources.Max.DiskMB},
	}
}

// Parse is Load for a document in memory: the root profile of doc (no aux
// profiles, env or flags), with unported features refused.
func Parse(doc []byte) (*Config, error) {
	c := Default()
	if err := LoadBytes(c, doc, "config"); err != nil {
		return nil, err
	}
	r, err := Resolve(c, nil, nil)
	if err != nil {
		return nil, err
	}
	if err := CheckPorted(r); err != nil {
		return nil, err
	}
	return r.Profiles[0].Config, nil
}

// MirrorPort is runner.registryMirror's port when the mirror is on the
// runner network's gateway gw (the firewall opens it; gha-scaleset
// cacheHostPorts), else 0.
func (c *Config) MirrorPort(gw netip.Addr) int {
	u, err := url.Parse(c.Run.RegistryMirror)
	if err != nil || u.Hostname() != gw.String() {
		return 0
	}
	p, _ := strconv.Atoi(u.Port())
	return p
}

// MirrorReachable reports whether runners can reach runner.registryMirror
// through the firewall: none set, a public or named host, the gateway gw, or
// a private address network.allow covers (gha-scaleset mirrorReachable).
func (c *Config) MirrorReachable(gw netip.Addr, allow []netfw.Allow) bool {
	u, err := url.Parse(c.Run.RegistryMirror)
	if c.Run.RegistryMirror == "" || err != nil || u.Hostname() == "" {
		return true
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || ip == gw || !blocked(ip) {
		return true
	}
	for _, a := range allow {
		if a.Prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func blocked(ip netip.Addr) bool {
	for _, b := range netfw.Blocked {
		if netip.MustParsePrefix(b).Contains(ip) {
			return true
		}
	}
	return false
}

// SandboxFS is runner.sandbox's filesystem settings for a runner
// (gha-scaleset applySandbox).
func (c *Config) SandboxFS() sandbox.FS {
	sb := c.Run.Sandbox
	return sandbox.FS{TmpBytes: sb.TmpMB << 20, TmpNoexec: sb.TmpNoexec, ShmBytes: sb.ShmMB << 20, ReadOnlyPaths: slices.Clone(sb.ReadOnly)}
}

// MirrorEnv is the runner env for runner.registryMirror (the image's
// entrypoint sets it as its dockerd's mirror), nil without one.
func (c *Config) MirrorEnv() []string {
	if c.Run.RegistryMirror == "" {
		return nil
	}
	return []string{"DOCKERD_REGISTRY_MIRROR=" + c.Run.RegistryMirror}
}
