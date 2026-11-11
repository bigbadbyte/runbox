package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/dnsfwd"
)

// runDNS is `gha-scaleset dns`: the runner DNS forwarder service (rfc
// GHA-018, unit gha-dns). It reads the same config as the daemon, needs no
// Docker access and only CAP_NET_BIND_SERVICE (port 53).
func runDNS(res *config.Resolved, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return serveDNS(ctx, res, log)
}

// runnerSubnet is the subnet the forwarder answers without registration:
// the /24 of dns.listen (the runner network's gateway IP; netfw creates
// runner networks as /24s). Registered runners are answered whatever their
// address (an adopted larger network); everything else is REFUSED.
func runnerSubnet(listen string) (netip.Prefix, error) {
	ap, err := netip.ParseAddrPort(listen)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("dns.listen %q: %w", listen, err)
	}
	return ap.Addr().Prefix(24)
}

// serveDNS runs the forwarder until ctx ends.
func serveDNS(ctx context.Context, res *config.Resolved, log *slog.Logger) error {
	d := res.DNS
	if !d.Enabled {
		return errors.New("dns.enabled is false")
	}
	subnet, err := runnerSubnet(d.Listen)
	if err != nil {
		return err
	}
	list, err := dnsfwd.NewServerList(d.Upstreams, dnsfwd.HostSource(hostDNSOf), 30*time.Second)
	if err != nil {
		return err
	}
	if upstreamOverride != nil {
		list = upstreamOverride
	}
	r := newResolver(res, subnet, list, log)
	udp, tcp, err := dnsfwd.Listen(ctx, d.Listen)
	if err != nil {
		return fmt.Errorf("dns.listen %s: %w", d.Listen, err)
	}
	ctl, err := dnsfwd.ListenUnix(d.Control, 0o660)
	if err != nil {
		for _, pc := range udp {
			pc.Close()
		}
		tcp.Close()
		return fmt.Errorf("dns.control: %w", err)
	}
	ctlSrv := &http.Server{Handler: dnsfwd.Control(r.res, r.clients), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = ctlSrv.Serve(ctl) }()
	servers := list.Servers()
	log.Info("DNS forwarder serving", "listen", d.Listen, "udpSockets", len(udp), "subnet", subnet, "upstreams", strings.Join(servers, ","),
		"timeout", d.Timeout.Duration, "attempts", d.Attempts, "cacheEntries", d.Cache.MaxEntries)
	if len(servers) == 0 {
		log.Warn("no upstream DNS servers found (dns.upstreams: host found none in the host's resolver files); every query fails until there are")
	} else if len(servers) == 1 {
		log.Warn("a single upstream DNS server: the forwarder retries it but can't fail over; add one to dns.upstreams", "server", servers[0])
	}
	err = (&dnsfwd.Server{H: r.res}).Serve(ctx, udp, tcp)
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = ctlSrv.Shutdown(sctx)
	_ = os.Remove(d.Control)
	log.Info("DNS forwarder stopped")
	return err
}

// upstreamOverride replaces the configured upstreams (tests only: a fake
// upstream on loopback, which dns.upstreams rightly refuses).
var upstreamOverride *dnsfwd.ServerList

// resolver is the forwarder's resolver and client map.
type resolver struct {
	res     *dnsfwd.Resolver
	clients *dnsfwd.Clients
}

// newResolver wires the config into a dnsfwd.Resolver; unknown runner
// addresses get the root runner config's AAAA policy.
func newResolver(res *config.Resolved, subnet netip.Prefix, list *dnsfwd.ServerList, log *slog.Logger) resolver {
	d := res.DNS
	def := dnsfwd.Client{Profile: config.RootMetricsName, AAAA: dnsfwd.PolicyOnlyIfNoA}
	if len(res.Profiles) > 0 {
		id := metricsID(res.Profiles[0])
		def = dnsfwd.Client{Profile: id.Profile, ScaleSet: id.ScaleSet, Driver: id.Driver, AAAA: res.Profiles[0].Run.DNS.AAAA}
	}
	clients := dnsfwd.NewClients(def)
	r := dnsfwd.NewResolver(dnsfwd.Options{
		Admit:     func(ip netip.Addr) bool { return subnet.Contains(ip) || clients.Known(ip) },
		HostProbe: isHostAddr,
		Servers:   list.Servers,
		Retry:     dnsfwd.RetryConfig{Timeout: d.Timeout.Duration, Attempts: d.Attempts},
		Cache: dnsfwd.CacheConfig{MaxEntries: d.Cache.MaxEntries, MinTTL: d.Cache.MinTTL.Duration, MaxTTL: d.Cache.MaxTTL.Duration,
			NegativeTTL: d.Cache.NegativeTTL.Duration, ServeStale: d.Cache.ServeStale.Duration},
		Clients: clients,
	})
	list.OnChange = func(old, cur []string) {
		r.Flush()
		log.Info("upstream DNS servers changed; cache flushed", "from", strings.Join(old, ","), "to", strings.Join(cur, ","))
	}
	return resolver{res: r, clients: clients}
}

// isHostAddr: ip is one of this host's own addresses (re-read per call;
// only the probe path asks, once per daemon start).
func isHostAddr(ip netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if h, ok := netip.AddrFromSlice(n.IP); ok && h.Unmap() == ip {
				return true
			}
		}
	}
	return false
}

// probeDNS checks the forwarder: control socket, then one lookup through
// the runner-facing address (for -check and startup).
func probeDNS(ctx context.Context, res *config.Resolved) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := dnsfwd.NewControlClient(res.DNS.Control).Stats(ctx); err != nil {
		return fmt.Errorf("control socket %s: %w", res.DNS.Control, err)
	}
	rc, n, err := dnsfwd.Probe(ctx, res.DNS.Listen, "github.com")
	if err != nil {
		return fmt.Errorf("lookup via %s: %w", res.DNS.Listen, err)
	}
	if rc != "NOERROR" || n == 0 {
		return fmt.Errorf("lookup of github.com via %s: %s, %d addresses", res.DNS.Listen, rc, n)
	}
	return nil
}

// dnsValue returns one resolved dns setting for shell helpers.
func dnsValue(res *config.Resolved, key string) (string, error) {
	d := res.DNS
	switch key {
	case "dns.enabled":
		return fmt.Sprint(d.Enabled && anyForwarder(res)), nil
	case "dns.listen":
		return d.Listen, nil
	case "dns.control":
		return d.Control, nil
	case "dns.port":
		ap, err := netip.ParseAddrPort(d.Listen)
		return fmt.Sprint(ap.Port()), err
	}
	return "", fmt.Errorf("unknown dns key %q", key)
}
