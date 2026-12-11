package config

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/netfw"
)

const adapterDoc = "url: https://github.com/acme\nname: acme\ntoken: tok\n"

func mustParse(t *testing.T, extra string) *Config {
	t.Helper()
	c, err := Parse([]byte(adapterDoc + extra))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var gw = netip.MustParseAddr("10.213.0.1")

// auto listens resolve to the gateway; both services on gives the cache
// url, tcp port and the forwarder's tcp+udp ports.
func TestEndpoints(t *testing.T) {
	c := mustParse(t, "runner: {registries: [Docker.io, ghcr.io]}\nregistryCache: {enabled: true}\n")
	if !c.UsesCache() || !c.UsesForwarder() {
		t.Fatal("both services in use")
	}
	e, err := c.Endpoints(gw)
	if err != nil {
		t.Fatal(err)
	}
	if e.CacheURL() != "http://10.213.0.1:5500" || e.DNS.String() != "10.213.0.1:53" {
		t.Fatalf("endpoints %+v", e)
	}
	want := []netfw.HostPort{{Port: 5500, Proto: "tcp"}, {Port: 53, Proto: "tcp"}, {Port: 53, Proto: "udp"}}
	if !slices.Equal(e.HostPorts(), want) {
		t.Fatalf("ports %v", e.HostPorts())
	}
	if !slices.Equal(c.Registries(), []string{"docker.io", "ghcr.io"}) {
		t.Fatalf("registries %v", c.Registries())
	}
	sub := netip.MustParsePrefix("10.213.0.0/24")
	a := c.Announce(e, sub)
	if a["/run/gha-registry-cache/control.sock"].Addr != "10.213.0.1:5500" || a["/run/gha-dns/control.sock"].Subnet != "10.213.0.0/24" {
		t.Fatalf("announce %v", a)
	}
	if a := c.Announce(Endpoints{DNS: e.DNS}, netip.Prefix{}); len(a) != 1 || a["/run/gha-dns/control.sock"].Subnet != "" {
		t.Fatalf("announce dns only %v", a)
	}
}

// Nothing in use: no endpoints, ports, url or resolvers.
func TestEndpointsOff(t *testing.T) {
	c := mustParse(t, "dns: {enabled: false}\n")
	e, err := c.Endpoints(gw)
	if err != nil || e.Cache.IsValid() || e.DNS.IsValid() || e.HostPorts() != nil || e.CacheURL() != "" || c.RunnerDNS(e, nil) != nil {
		t.Fatalf("%+v %v", e, err)
	}
}

// An explicit listen address off the gateway can't be reached by runners.
func TestEndpointsOffGateway(t *testing.T) {
	for doc, want := range map[string]string{
		"dns: {listen: '10.9.9.9:53'}\n": "dns.listen",
		"runner: {registries: [docker.io]}\nregistryCache: {enabled: true, listen: '10.9.9.9:5500'}\n": "registryCache.listen",
	} {
		if _, err := mustParse(t, doc).Endpoints(gw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if _, err := mustParse(t, "dns: {listen: '10.213.0.1:5353'}\n").Endpoints(gw); err != nil {
		t.Fatalf("explicit gateway: %v", err)
	}
}

// The forwarder first, then the host's servers unless fallback is off.
func TestRunnerDNS(t *testing.T) {
	host := []netip.Addr{netip.MustParseAddr("192.0.2.53")}
	e := Endpoints{DNS: netip.AddrPortFrom(gw, 53)}
	if got := mustParse(t, "").RunnerDNS(e, host); !slices.Equal(got, []string{"10.213.0.1", "192.0.2.53"}) {
		t.Fatalf("fallback %v", got)
	}
	if got := mustParse(t, "runner: {dns: {fallback: false}}\n").RunnerDNS(e, host); !slices.Equal(got, []string{"10.213.0.1"}) {
		t.Fatalf("no fallback %v", got)
	}
}

func TestPoolSpec(t *testing.T) {
	c := mustParse(t, "labels: [gpu]\nrunnerGroup: ci\nrunner: {resources: {max: {cpus: 2, memoryMB: 4096, diskMB: 9000}}}\n")
	want := ci.PoolSpec{
		Profile: "root", Name: "acme", Labels: c.AllLabels(), MaxRunners: c.MaxRunners, Group: "ci",
		URL: "https://github.com/acme", Version: "1.0", Credentials: ci.Credentials{Token: "tok"},
	}
	got := c.PoolSpec("root", "1.0")
	if got.Name != want.Name || got.Group != want.Group || got.URL != want.URL || got.Credentials != want.Credentials ||
		!slices.Equal(got.Labels, want.Labels) || got.Profile != "root" || got.Version != "1.0" || got.MaxRunners != want.MaxRunners ||
		got.Capacity != (ci.Capacity{CPUs: 2, MemoryMB: 4096, DiskMB: 9000}) {
		t.Fatalf("%+v", got)
	}
}

func TestParseErrors(t *testing.T) {
	for doc, want := range map[string]string{
		"url: [":                                     "config",
		adapterDoc + "maxRunners: -1\n":              "maxRunners",
		adapterDoc + "user: {}\n":                    "",
		adapterDoc + "metrics: {exemplars: false}\n": "metrics.exemplars: not ported",
	} {
		withUnported(t, "metrics.exemplars")
		if _, err := Parse([]byte(doc)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", doc, err)
		}
	}
}

// withUnported stands in keys for Unported (empty: everything is ported).
func withUnported(t *testing.T, keys ...string) {
	t.Helper()
	old := Unported
	Unported = keys
	t.Cleanup(func() { Unported = old })
}

// Defaults pass; an unported key away from its default (in a profile or
// root-only) is refused naming it; aux profiles and runner.priority pass.
func TestCheckPorted(t *testing.T) {
	withUnported(t, "metrics.exemplars", "metrics.perRun.")
	res := func(doc string) *Resolved {
		t.Helper()
		c := Default()
		if err := LoadBytes(c, []byte(adapterDoc+doc), "config"); err != nil {
			t.Fatal(err)
		}
		r, err := Resolve(c, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if err := CheckPorted(res("")); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	for doc, want := range map[string]string{
		"metrics: {perRun: {enabled: true}}\n": "metrics.perRun.enabled",
		"metrics: {exemplars: false}\n":        "metrics.exemplars",
	} {
		if err := CheckPorted(res(doc)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if err := CheckPorted(res("runner: {priority: 3}\naux: {p: {name: p-ci, url: https://github.com/acme}}\n")); err != nil {
		t.Errorf("aux, priority: %v", err)
	}
	if err := CheckPorted(res("runner: {sandbox: {host: {runMB: 64}}}\n")); err != nil {
		t.Errorf("host sandbox (ported): %v", err)
	}
	if err := CheckPorted(res("host: {capacity: {diskMB: 9000}, reserve: {diskMB: 10}}\n")); err != nil {
		t.Errorf("host disk: %v", err)
	}
	if err := CheckPorted(res("runner: {sandbox: {tmpMB: 64, shmMB: 64, readOnly: [/etc]}}\n")); err != nil {
		t.Errorf("container sandbox: %v", err)
	}
	if !unported("metrics.perRun.enabled") || unported("metrics.perRunX") || unported("config.interval") || unported("runner.image") || unported("user") {
		t.Fatal("unported matching")
	}
}

// A mirror on the gateway opens its port; a private one needs network.allow;
// public or named hosts pass. The env reaches the runner's dockerd.
func TestRegistryMirror(t *testing.T) {
	allow := []netfw.Allow{{Prefix: netip.MustParsePrefix("192.168.1.0/24")}}
	for m, want := range map[string]struct {
		port      int
		reachable bool
	}{
		"":                        {0, true},
		"http://10.213.0.1:5000":  {5000, true},
		"http://192.168.1.5:5000": {0, true},
		"http://192.168.2.5:5000": {0, false},
		"https://mirror.example":  {0, true},
		"https://203.0.113.9:443": {0, true},
		"http://10.213.0.1":       {0, true},
		"http://[::1]:5000":       {0, true}, // gha-scaleset's blocklist is IPv4 only
		"http://%zz":              {0, true},
	} {
		c := mustParse(t, "")
		c.Run.RegistryMirror = m
		if p, r := c.MirrorPort(gw), c.MirrorReachable(gw, allow); p != want.port || r != want.reachable {
			t.Errorf("%q: port %d reachable %v", m, p, r)
		}
	}
	c := mustParse(t, "")
	if c.MirrorEnv() != nil {
		t.Fatal("env without a mirror")
	}
	c.Run.RegistryMirror = "http://10.213.0.1:5000"
	if !slices.Equal(c.MirrorEnv(), []string{"DOCKERD_REGISTRY_MIRROR=http://10.213.0.1:5000"}) {
		t.Fatalf("env %v", c.MirrorEnv())
	}
}
