package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"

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
// what runners get, and the loops that keep the services in step.
type Services struct {
	cfg       *config.Config
	Endpoints config.Endpoints
	Subnet    netip.Prefix
	// RunnerDNS is the runners' resolver list (nil = the engine's default).
	RunnerDNS []string
	ctl       Controls
	link      *hostsvc.DNSLink
	fw        hostsvc.FirewallCheck
	// FirewallOK, if set, gets each firewall drift check result (metric).
	FirewallOK func(bool)
	log        *slog.Logger
}

// Host is what the services link reads from the host.
type Host struct {
	Nets     Nets
	HostDNS  []netip.Addr // the host's upstream servers (the forwarder's fallback)
	Controls Controls
	IPT      netfw.Runner // reads the runner firewall for the drift check; nil = no check
}

// NewServices reads the runner network (it must exist: -setup-network
// creates it) when runners use a service, and resolves the endpoints.
func NewServices(ctx context.Context, c *config.Config, hst Host, log *slog.Logger) (*Services, error) {
	nets, hostDNS, ctl := hst.Nets, hst.HostDNS, hst.Controls
	s := &Services{cfg: c, ctl: ctl, log: log.With("component", "host-services")}
	s.fw = hostsvc.FirewallCheck{IPT: hst.IPT, Every: c.DNS.CheckInterval.Duration, Log: s.log}
	if !c.UsesCache() && !c.UsesForwarder() {
		return s, nil
	}
	n, found, err := nets.Inspect(ctx, c.Run.Network)
	if err != nil || !found {
		return nil, fmt.Errorf("runner network %s: not found (run -setup-network as root first): %v", c.Run.Network, err)
	}
	gw, err1 := netip.ParseAddr(n.Gateway)
	sub, err2 := netip.ParsePrefix(n.Subnet)
	if err1 != nil || err2 != nil || !gw.Is4() {
		return nil, fmt.Errorf("runner network %s: no IPv4 gateway (%q, %q)", c.Run.Network, n.Gateway, n.Subnet)
	}
	if s.Endpoints, err = c.Endpoints(gw); err != nil {
		return nil, err
	}
	s.Subnet, s.RunnerDNS = sub.Masked(), c.RunnerDNS(s.Endpoints, hostDNS)
	if s.Endpoints.DNS.IsValid() && hst.IPT != nil {
		s.fw.Want = dnsRules(gw, s.Endpoints.DNS.Port())
	}
	if s.Endpoints.DNS.IsValid() {
		s.link = &hostsvc.DNSLink{C: ctl.DNS, Log: s.log,
			Client: hostsvc.DNSClient{Profile: "root", ScaleSet: c.Name, Driver: "github", AAAA: c.Run.DNS.AAAA},
			Addr: func(ctx context.Context, id string) (netip.Addr, error) {
				return nets.ContainerIP(ctx, id, c.Run.Network)
			},
		}
	}
	return s, nil
}

// Apply sets the scaler options: per-runner cache tokens, and a DNS
// re-sync whenever runners change.
func (s *Services) Apply(o *scaler.Options) {
	o.Cache = CacheOptions(s.cfg, s.Endpoints.CacheURL(), s.ctl.CacheReg)
	if s.link != nil {
		o.OnChange = s.link.Kick
	}
}

// Start announces the listen addresses (rfc GHA-020) and runs the
// re-announce, cache token and DNS loops until ctx ends.
func (s *Services) Start(ctx context.Context, sc *scaler.Scaler, sb Lister) {
	targets := s.cfg.Announce(s.Endpoints, s.Subnet)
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
		}.Run(ctx, func(ctx context.Context) error { return s.ctl.Cache.Sync(ctx, sc.CacheTokens()) })
	}
	if s.link != nil {
		s.link.IDs = func(ctx context.Context) ([]string, error) { return containerIDs(ctx, sb) }
		go s.link.Run(ctx)
	}
	s.fw.OK = s.FirewallOK
	go s.fw.Run(ctx)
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

func containerIDs(ctx context.Context, sb Lister) ([]string, error) {
	infos, err := sb.List(ctx, Client)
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
