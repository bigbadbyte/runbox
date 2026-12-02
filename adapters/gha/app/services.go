package app

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"sync"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/hostsvc"
	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/hub"
)

// Nets reads the runner network and its containers (dockernet implements it).
type Nets interface {
	Inspect(ctx context.Context, name string) (n netsetup.Network, found bool, err error)
	ContainerIP(ctx context.Context, id, network string) (netip.Addr, error)
}

// Lister lists the adapter's sandboxes (the hub).
type Lister interface {
	List(ctx context.Context, client string) ([]hub.SandboxInfo, error)
}

// Controls are the services' control clients; production uses the
// hostsvc clients on the configured sockets.
type Controls struct {
	Cache interface {
		Sync(context.Context, []string) error
	}
	CacheReg scaler.RegistryCache
	DNS      hostsvc.DNSSyncer
	Announce func(ctx context.Context, targets map[string]hostsvc.Listen) map[string]error
}

// RealControls are the clients on c's control sockets.
func RealControls(c *config.Config) Controls {
	cc := hostsvc.NewCacheClient(c.RegistryCache.Control)
	return Controls{Cache: cc, CacheReg: cc, DNS: hostsvc.NewDNSControl(c.DNS.Control), Announce: hostsvc.AnnounceAll}
}

// Services links the adapter to gha-scaleset's registry cache and DNS
// forwarder on the runner network: their addresses (auto = the gateway),
// what each profile's runners get, and the loops that keep the services in
// step. The services' addresses and sockets are root keys; whether a
// profile's runners use them is the profile's.
type Services struct {
	mu  sync.RWMutex // res and profiles (Reload)
	res *config.Resolved
	// Endpoints are the services any profile's runners use (announced,
	// and opened in the firewall).
	Endpoints config.Endpoints
	Subnet    netip.Prefix
	profiles  map[string]profileSvc // by profile id
	ctl       Controls
	link      *hostsvc.DNSLink
	fw        hostsvc.FirewallCheck
	// FirewallOK, if set, gets each firewall drift check result (metric).
	FirewallOK func(bool)
	log        *slog.Logger
	gw         netip.Addr   // the runner network's gateway (invalid: no service used)
	hostDNS    []netip.Addr // the forwarder's fallback servers
}

// profileSvc is what one profile's runners get.
type profileSvc struct {
	cfg       *config.Config
	ep        config.Endpoints
	runnerDNS []string
	dns       hostsvc.DNSClient
}

// Host is what the services link reads from the host.
type Host struct {
	Nets     Nets
	HostDNS  []netip.Addr // the host's upstream servers (the forwarder's fallback)
	Controls Controls
	IPT      netfw.Runner // reads the runner firewall for the drift check; nil = no check
}

// UsesServices: some profile's runners use the registry cache or the DNS
// forwarder.
func UsesServices(res *config.Resolved) bool {
	for _, p := range res.Profiles {
		if p.UsesCache() || p.UsesForwarder() {
			return true
		}
	}
	return false
}

// NewServices reads the runner network (it must exist: -setup-network
// creates it) when runners use a service, and resolves the endpoints.
func NewServices(ctx context.Context, res *config.Resolved, hst Host, log *slog.Logger) (*Services, error) {
	root := res.Profiles[0].Config // the services' keys are root keys
	s := &Services{res: res, ctl: hst.Controls, profiles: map[string]profileSvc{}, log: log.With("component", "host-services")}
	s.fw = hostsvc.FirewallCheck{IPT: hst.IPT, Every: root.DNS.CheckInterval.Duration, Log: s.log}
	if !UsesServices(res) {
		return s, nil
	}
	gw, err := s.network(ctx, hst.Nets, root.Run.Network)
	if err != nil {
		return nil, err
	}
	s.gw, s.hostDNS = gw, hst.HostDNS
	if s.profiles, err = s.resolve(res); err != nil {
		return nil, err
	}
	for _, ps := range s.profiles {
		s.Endpoints.Cache = cmp.Or(s.Endpoints.Cache, ps.ep.Cache)
		s.Endpoints.DNS = cmp.Or(s.Endpoints.DNS, ps.ep.DNS)
	}
	if s.Endpoints.DNS.IsValid() && hst.IPT != nil {
		s.fw.Want = dnsRules(gw, s.Endpoints.DNS.Port())
	}
	if s.Endpoints.DNS.IsValid() {
		s.link = &hostsvc.DNSLink{C: s.ctl.DNS, Log: s.log,
			Addr: func(ctx context.Context, id string) (netip.Addr, error) {
				return hst.Nets.ContainerIP(ctx, id, root.Run.Network)
			},
		}
	}
	return s, nil
}

// network reads the runner network's gateway and subnet.
func (s *Services) network(ctx context.Context, nets Nets, name string) (netip.Addr, error) {
	n, found, err := nets.Inspect(ctx, name)
	if err != nil || !found {
		return netip.Addr{}, fmt.Errorf("runner network %s: not found (run -setup-network as root first): %v", name, err)
	}
	gw, err1 := netip.ParseAddr(n.Gateway)
	sub, err2 := netip.ParsePrefix(n.Subnet)
	if err1 != nil || err2 != nil || !gw.Is4() {
		return netip.Addr{}, fmt.Errorf("runner network %s: no IPv4 gateway (%q, %q)", name, n.Gateway, n.Subnet)
	}
	s.Subnet = sub.Masked()
	return gw, nil
}

func profileServices(p config.Profile, gw netip.Addr, hostDNS []netip.Addr) (profileSvc, error) {
	ep, err := p.Endpoints(gw)
	if err != nil {
		return profileSvc{}, err
	}
	return profileSvc{cfg: p.Config, ep: ep, runnerDNS: p.RunnerDNS(ep, hostDNS),
		dns: hostsvc.DNSClient{Profile: p.MetricsName(), ScaleSet: p.Name, Driver: "github", AAAA: p.Run.DNS.AAAA}}, nil
}

// resolve is what every profile of res gets on the gateway.
func (s *Services) resolve(res *config.Resolved) (map[string]profileSvc, error) {
	out := map[string]profileSvc{}
	if !s.gw.IsValid() {
		return out, nil
	}
	for _, p := range res.Profiles {
		ps, err := profileServices(p, s.gw, s.hostDNS)
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.ID, err)
		}
		out[p.ID] = ps
	}
	return out, nil
}

// Reload re-resolves the profiles' side from res (a config reload: their
// resolvers, added and removed profiles). The services' own addresses and
// whether any runner uses them are root-phase inputs: a change there
// restarts the daemon instead (gha-scaleset rfc GHA-029 rootShape).
func (s *Services) Reload(res *config.Resolved) error {
	ps, err := s.resolve(res)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.res, s.profiles = res, ps
	s.mu.Unlock()
	return nil
}

func (s *Services) profile(id string) (profileSvc, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ps, ok := s.profiles[id]
	return ps, ok
}

// RunnerDNS is profile id's runners' resolver list (nil = the engine's
// default).
func (s *Services) RunnerDNS(id string) []string {
	ps, _ := s.profile(id)
	return ps.runnerDNS
}

// Apply sets profile id's scaler options: per-runner cache tokens, and a
// DNS re-sync whenever runners change.
func (s *Services) Apply(id string, o *scaler.Options) {
	ps, ok := s.profile(id)
	if !ok {
		return
	}
	o.Cache = CacheOptions(ps.cfg, ps.ep.CacheURL(), s.ctl.CacheReg)
	if s.link != nil && ps.ep.DNS.IsValid() {
		o.OnChange = s.link.Kick
	}
}

// Start announces the listen addresses (rfc GHA-020) and runs the
// re-announce, cache token and DNS loops until ctx ends. tokens are the
// cache tokens of every profile's runners.
func (s *Services) Start(ctx context.Context, tokens func() []string, sb Lister) {
	targets := s.res.Profiles[0].Announce(s.Endpoints, s.Subnet)
	if len(targets) > 0 {
		go hostsvc.Loop{Every: hostsvc.SyncEvery,
			Down: func(err error) {
				s.log.Warn("can't tell a host service where to listen; runners use their fallback until it is back", "err", err)
			},
			Up: func() { s.log.Info("host services listening again") },
		}.Run(ctx, func(ctx context.Context) error { return firstErr(s.ctl.Announce(ctx, targets)) })
	}
	if s.Endpoints.Cache.IsValid() {
		go hostsvc.Loop{Every: hostsvc.SyncEvery,
			Down: func(err error) {
				s.log.Warn("registry cache unreachable; runners pull directly until it is back", "err", err)
			},
			Up: func() { s.log.Info("registry cache reachable again; runner tokens re-synced") },
		}.Run(ctx, func(ctx context.Context) error { return s.ctl.Cache.Sync(ctx, tokens()) })
	}
	if s.link != nil {
		s.link.Runners = func(ctx context.Context) (map[string]hostsvc.DNSClient, error) { return s.dnsRunners(ctx, sb) }
		go s.link.Run(ctx)
	}
	s.fw.OK = s.FirewallOK
	go s.fw.Run(ctx)
}

// dnsRunners are the runners of the profiles that use the forwarder, with
// their profile's client.
func (s *Services) dnsRunners(ctx context.Context, sb Lister) (map[string]hostsvc.DNSClient, error) {
	out := map[string]hostsvc.DNSClient{}
	s.mu.RLock()
	res := s.res
	s.mu.RUnlock()
	for _, p := range res.Profiles {
		ps, _ := s.profile(p.ID)
		if !ps.ep.DNS.IsValid() {
			continue
		}
		ids, err := containerIDs(ctx, sb, NamesOf(p.ID).Client)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			out[id] = ps.dns
		}
	}
	return out, nil
}

// dnsRules are the host-chain rules that let runners reach the forwarder
// on gw:port (what -setup-network installs; the drift check looks for them).
func dnsRules(gw netip.Addr, port uint16) []netfw.Rule {
	var out []netfw.Rule
	for _, proto := range []string{"tcp", "udp"} {
		out = append(out, netfw.HostPortRule(gw, netfw.HostPort{Port: int(port), Proto: proto}))
	}
	return out
}

func containerIDs(ctx context.Context, sb Lister, client string) ([]string, error) {
	infos, err := sb.List(ctx, client)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, i := range infos {
		if i.ID != "" {
			out = append(out, i.ID)
		}
	}
	return out, nil
}

// firstErr returns one error of errs (sorted by socket), or nil.
func firstErr(errs map[string]error) error {
	var first error
	var key string
	for k, err := range errs {
		if first == nil || k < key {
			first, key = err, k
		}
	}
	return first
}
