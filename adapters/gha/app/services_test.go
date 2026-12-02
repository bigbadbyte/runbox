package app

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/hostsvc"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/hub"
)

// fakeNets is the runner network 10.213.0.0/24; containers get .2, .3, ...
type fakeNets struct {
	n     netsetup.Network
	found bool
	err   error
}

func (f fakeNets) Inspect(context.Context, string) (netsetup.Network, bool, error) {
	return f.n, f.found, f.err
}
func (f fakeNets) ContainerIP(_ context.Context, id, _ string) (netip.Addr, error) {
	if id == "" {
		return netip.Addr{}, errors.New("no id")
	}
	return netip.AddrFrom4([4]byte{10, 213, 0, byte(len(id))}), nil
}

func goodNets() fakeNets {
	return fakeNets{found: true, n: netsetup.Network{Subnet: "10.213.0.0/24", Gateway: "10.213.0.1"}}
}

// seen is what the services were told.
type seen struct {
	reg      []string
	unreg    []string
	synced   [][]string
	dns      []map[netip.Addr]hostsvc.DNSClient
	announce []map[string]hostsvc.Listen
}

// svcs records what the services were told.
type svcs struct {
	mu       sync.Mutex
	reg      []string
	unreg    []string
	synced   [][]string
	dns      []map[netip.Addr]hostsvc.DNSClient
	announce []map[string]hostsvc.Listen
	fail     bool
}

func (f *svcs) Register(_ context.Context, t string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reg = append(f.reg, t)
	return nil
}
func (f *svcs) Unregister(_ context.Context, t string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unreg = append(f.unreg, t)
	return nil
}
func (f *svcs) Sync(_ context.Context, t []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.synced = append(f.synced, t)
	return f.failErr()
}
func (f *svcs) failErr() error {
	if f.fail {
		return errors.New("down")
	}
	return nil
}

type dnsSvc struct{ *svcs }

func (f dnsSvc) Sync(_ context.Context, all map[netip.Addr]hostsvc.DNSClient) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dns = append(f.dns, maps.Clone(all))
	return f.failErr()
}

func (f *svcs) controls() Controls {
	return Controls{Cache: f, CacheReg: f, DNS: dnsSvc{f}, Announce: func(_ context.Context, t map[string]hostsvc.Listen) map[string]error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.announce = append(f.announce, t)
		if f.fail {
			return map[string]error{"/b": errors.New("b"), "/a": errors.New("a")}
		}
		return nil
	}}
}

func (f *svcs) snapshot() seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return seen{reg: slices.Clone(f.reg), unreg: slices.Clone(f.unreg), synced: slices.Clone(f.synced),
		dns: slices.Clone(f.dns), announce: slices.Clone(f.announce)}
}

func cacheConfig(t *testing.T) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte("url: https://github.com/acme\nname: acme\ntoken: t\nmaxRunners: 2\n" +
		"runner: {registries: [docker.io]}\nregistryCache: {enabled: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var discard = slog.New(slog.DiscardHandler)

// Runners get a registered cache token as env and label, the forwarder as
// DNS; the loops announce, re-sync tokens and register runner IPs; a
// removed runner's token is unregistered.
func TestServicesEndToEnd(t *testing.T) {
	hostsvc.SyncEvery = 10 * time.Millisecond
	c := cacheConfig(t)
	f := &svcs{}
	s, err := NewServices(bg, oneProfile(c), Host{goodNets(), []netip.Addr{netip.MustParseAddr("192.0.2.53")}, f.controls(), nil}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.RunnerDNS(config.DefaultProfile), []string{"10.213.0.1", "192.0.2.53"}) {
		t.Fatalf("runner dns %v", s.RunnerDNS(config.DefaultProfile))
	}
	h, specs := newHubDNS(t, c, s.RunnerDNS(config.DefaultProfile))
	o := ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil)
	s.Apply(config.DefaultProfile, &o)
	sc, err := scaler.New(o, pool{}, h)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	s.Start(ctx, sc.CacheTokens, h)
	sc.SetOnline(true)
	if err := sc.HandleEvent(bg, ci.Event{Demand: 1}); err != nil {
		t.Fatal(err)
	}
	sp := (*specs)[0]
	tok := sp.Labels[scaler.LabelCacheToken]
	if tok == "" || !slices.Contains(sp.Env, "GHA_REGISTRY_CACHE_TOKEN="+tok) ||
		!slices.Contains(sp.Env, "GHA_REGISTRY_CACHE_URL=http://10.213.0.1:5500") || !slices.Equal(sp.DNS, s.RunnerDNS(config.DefaultProfile)) {
		t.Fatalf("spec %+v", sp)
	}
	waitFor(t, func(v seen) bool {
		return len(v.announce) > 0 && slices.ContainsFunc(v.synced, func(x []string) bool { return slices.Equal(x, []string{tok}) }) &&
			slices.ContainsFunc(v.dns, func(m map[netip.Addr]hostsvc.DNSClient) bool { return len(m) == 1 })
	}, f)
	v := f.snapshot()
	if !slices.Equal(v.reg, []string{tok}) || v.announce[0]["/run/gha-registry-cache/control.sock"].Addr != "10.213.0.1:5500" {
		t.Fatalf("services %+v", v)
	}
	for _, cl := range v.dns[len(v.dns)-1] {
		if cl != (hostsvc.DNSClient{Profile: "root", ScaleSet: "acme", Driver: "github", AAAA: "onlyIfNoA"}) {
			t.Fatalf("dns client %+v", cl)
		}
	}
	sc.Shutdown(bg, true)
	if v := f.snapshot(); !slices.Equal(v.unreg, []string{tok}) {
		t.Fatalf("unregister %v", v.unreg)
	}
}

func waitFor(t *testing.T, ok func(seen) bool, f *svcs) {
	t.Helper()
	for range 400 {
		if ok(f.snapshot()) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never: %+v", f.snapshot())
}

// Failing services are only logged; the loops keep going.
func TestServicesDown(t *testing.T) {
	hostsvc.SyncEvery = 5 * time.Millisecond
	f := &svcs{fail: true}
	s, err := NewServices(bg, oneProfile(cacheConfig(t)), Host{goodNets(), nil, f.controls(), nil}, discard)
	if err != nil {
		t.Fatal(err)
	}
	sc, _ := scaler.New(ScalerOptions(config.DefaultProfile, cacheConfig(t), "github/v1", "", nil), pool{}, nil)
	ctx, cancel := context.WithCancel(bg)
	s.Start(ctx, sc.CacheTokens, lister{err: errors.New("hub")})
	waitFor(t, func(v seen) bool { return len(v.announce) > 2 && len(v.synced) > 2 }, f)
	f.mu.Lock()
	f.fail = false
	f.mu.Unlock()
	waitFor(t, func(v seen) bool { return len(v.announce) > 4 }, f)
	cancel()
	if err := firstErr(map[string]error{"/b": errors.New("b"), "/a": errors.New("a")}); err.Error() != "a" {
		t.Fatalf("firstErr %v", err)
	}
}

type lister struct {
	infos []hub.SandboxInfo
	err   error
}

func (l lister) List(context.Context, string) ([]hub.SandboxInfo, error) { return l.infos, l.err }

func TestContainerIDs(t *testing.T) {
	ids, err := containerIDs(bg, lister{infos: []hub.SandboxInfo{{ID: "a"}, {}, {ID: "b"}}}, Client)
	if err != nil || !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("%v %v", ids, err)
	}
}

// No service in use: the network isn't read. A missing network, one
// without IPv4, or a listen address off the gateway stops the start.
func TestNewServicesErrors(t *testing.T) {
	c := cacheConfig(t)
	offc := *c
	off := &offc
	off.RegistryCache.Enabled, off.DNS.Enabled = false, false
	if s, err := NewServices(bg, oneProfile(off), Host{nil, nil, Controls{}, nil}, discard); err != nil || s.RunnerDNS(config.DefaultProfile) != nil {
		t.Fatalf("off: %v", err)
	}
	var o scaler.Options
	s, _ := NewServices(bg, oneProfile(off), Host{nil, nil, Controls{}, nil}, discard)
	s.Apply(config.DefaultProfile, &o)
	s.Start(bg, nil, nil)
	if o.Cache.Client != nil || o.OnChange != nil {
		t.Fatalf("off options %+v", o)
	}
	badc := *c
	bad := &badc
	bad.DNS.Listen = "10.9.9.9:53"
	for name, tc := range map[string]struct {
		c    *config.Config
		n    fakeNets
		want string
	}{
		"missing": {c, fakeNets{}, "not found"},
		"error":   {c, fakeNets{err: errors.New("x")}, "not found"},
		"no ipv4": {c, fakeNets{found: true, n: netsetup.Network{Gateway: "fd00::1", Subnet: "fd00::/64"}}, "IPv4"},
		"listen":  {bad, goodNets(), "dns.listen"},
	} {
		if _, err := NewServices(bg, oneProfile(tc.c), Host{tc.n, nil, Controls{}, nil}, discard); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if RealControls(c).Announce == nil || CacheOptions(c, "", nil).Client != nil {
		t.Fatal("controls")
	}
}

func newHubDNS(t *testing.T, c *config.Config, dns []string) (*hub.Hub, *[]sandbox.Spec) {
	t.Helper()
	old := testDNS
	testDNS = dns
	defer func() { testDNS = old }()
	return newHub(t, c)
}

// With a firewall reader and the forwarder on, the drift check reads the
// host chain for the forwarder's tcp+udp rules and reports the result;
// without a reader there's no check.
func TestServicesFirewallCheck(t *testing.T) {
	c := cacheConfig(t)
	c.DNS.CheckInterval.Duration = 10 * time.Millisecond
	gw := netip.MustParseAddr("10.213.0.1")
	var chain strings.Builder
	chain.WriteString("-N GHA-CI-IN\n")
	for _, r := range dnsRules(gw, config.DNSPort) {
		chain.WriteString(strings.Join(r, " ") + "\n")
	}
	ipt := func(...string) (string, error) { return chain.String(), nil }
	f := &svcs{}
	s, err := NewServices(bg, oneProfile(c), Host{goodNets(), nil, f.controls(), ipt}, discard)
	if err != nil || len(s.fw.Want) != 2 {
		t.Fatalf("want %v err %v", s.fw.Want, err)
	}
	got := make(chan bool, 8)
	s.FirewallOK = func(ok bool) {
		select {
		case got <- ok:
		default:
		}
	}
	sc, _ := scaler.New(ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil), pool{}, nil)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	s.Start(ctx, sc.CacheTokens, lister{})
	if !<-got {
		t.Fatal("installed rules reported missing")
	}
	if s, _ := NewServices(bg, oneProfile(c), Host{goodNets(), nil, f.controls(), nil}, discard); len(s.fw.Want) != 0 {
		t.Fatalf("check without a reader: %v", s.fw.Want)
	}
}

// Each profile's runners register with its own client; a profile without
// the forwarder isn't listed.
func TestDNSRunnersProfiles(t *testing.T) {
	r := admRes(t, "name: acme\ndns: {enabled: true}\naux: {big: {name: big, url: https://github.com/acme}, "+
		"off: {name: off, url: https://github.com/acme, runner: {dns: {use: host}}}}\n")
	s, err := NewServices(bg, r, Host{goodNets(), nil, (&svcs{}).controls(), nil}, discard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.dnsRunners(bg, clientLister{})
	if err != nil {
		t.Fatal(err)
	}
	if got["id-gha"].Profile != "root" || got["id-gha-big"].Profile != "big" || got["id-gha-big"].ScaleSet != "big" {
		t.Fatalf("%+v", got)
	}
	if _, ok := got["id-gha-off"]; ok {
		t.Fatalf("off listed: %+v", got)
	}
	if _, err := s.dnsRunners(bg, lister{err: errors.New("hub")}); err == nil {
		t.Fatal("list error")
	}
	var o scaler.Options
	s.Apply("nope", &o)
	if o.OnChange != nil {
		t.Fatal("unknown profile")
	}
}

type clientLister struct{}

func (clientLister) List(_ context.Context, c string) ([]hub.SandboxInfo, error) {
	return []hub.SandboxInfo{{ID: "id-" + c}}, nil
}
