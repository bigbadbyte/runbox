// Package netsetup installs (or checks) the runner network and its firewall
// the way gha-scaleset's root phase does (rfc GHA-009, RFC 061 Q13): the
// engine network named by runner.network is adopted or created, the host's
// upstream DNS, routes and addresses are detected, and netfw's GHA-CI /
// GHA-CI-IN chains are installed without an unfiltered window.
//
// It needs root (iptables, the engine socket) and runs as a separate step
// (sandbox-adapter-gha -setup-network) before the unprivileged adapter
// starts. The host chain opens the gateway ports of gha-scaleset's host
// services the runners use (registry cache tcp, DNS forwarder udp+tcp),
// network.allow entries that are host addresses, and established traffic.
package netsetup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"

	"github.com/bigbadbyte/runbox/adapters/gha/hostnet"
	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
)

// Network is what the engine reports about the runner network.
type Network struct {
	Subnet, Gateway string // first IPv4 IPAM entry
	Bridge          string // bridge interface; "" = not a bridge network
	IPv6            bool
}

// Networks is the engine's network API (dockernet implements it).
type Networks interface {
	// Inspect returns the network; found is false when it does not exist.
	Inspect(ctx context.Context, name string) (n Network, found bool, err error)
	// Subnets lists the subnets of every engine network.
	Subnets(ctx context.Context) ([]string, error)
	// Create makes the runner bridge network h describes.
	Create(ctx context.Context, h netfw.Host) error
}

// Host reads the host's facts; tests replace it.
type Host struct {
	DNS    func(in *netfw.Inputs) // resolver files
	Routes func() []string
	Addrs  func() []string
}

// RealHost reads this machine.
var RealHost = Host{DNS: hostnet.GatherDNS, Routes: hostnet.Routes, Addrs: hostnet.IPv4Addrs}

// Options are one setup or check.
type Options struct {
	Network string   // runner.network
	Allow   []string // network.allow
	Check   bool     // verify only: no network is created, no rule changed
	// Ports returns the gateway ports runners may reach, or why the
	// services' addresses don't fit this network (allow: the parsed
	// network.allow); nil = none.
	Ports func(gw netip.Addr, allow []netfw.Allow) ([]netfw.HostPort, error)
	Nets  Networks
	Host  Host
	Run   netfw.Runner // iptables; netfw.IPTables in production
	Log   *slog.Logger
}

// Setup adopts or creates the network, then installs (or with Check,
// verifies) the firewall. It returns the network it acted on.
func Setup(ctx context.Context, o Options) (netfw.Host, error) {
	h, allow, err := detect(ctx, o)
	if err != nil {
		return netfw.Host{}, err
	}
	if !h.Exists {
		if o.Check {
			return h, fmt.Errorf("network %s does not exist (run -setup-network)", h.Network)
		}
		if err := o.Nets.Create(ctx, h); err != nil {
			return h, fmt.Errorf("create network %s: %w", h.Network, err)
		}
	}
	var ports []netfw.HostPort
	if o.Ports != nil {
		if ports, err = o.Ports(h.Gateway, allow); err != nil {
			return h, err
		}
	}
	fw, host, jumps := netfw.Rules(h, allow, ports)
	sum := netfw.Summary(h, allow, ports)
	if o.Check {
		if err := netfw.Check(o.Run, fw, host, jumps); err != nil {
			return h, fmt.Errorf("firewall: %w", err)
		}
		o.Log.Info("firewall ok", "summary", sum)
		return h, nil
	}
	if err := netfw.Apply(o.Run, fw, host, jumps); err != nil {
		return h, fmt.Errorf("firewall: %w", err)
	}
	o.Log.Info("firewall set up", "summary", sum)
	return h, nil
}

// detect gathers the inputs and turns them into the network and the
// parsed allow list.
func detect(ctx context.Context, o Options) (netfw.Host, []netfw.Allow, error) {
	in, err := Gather(ctx, o.Nets, o.Host, o.Network)
	if err != nil {
		return netfw.Host{}, nil, err
	}
	h, err := netfw.Detect(in)
	if err != nil {
		return netfw.Host{}, nil, fmt.Errorf("firewall: %w", err)
	}
	allow, err := netfw.ParseAllowList(o.Allow, h.Subnet)
	return h, allow, err
}

// Gather collects the facts netfw.Detect needs.
func Gather(ctx context.Context, nets Networks, host Host, name string) (netfw.Inputs, error) {
	if name == "" {
		return netfw.Inputs{}, errors.New("runner.network is empty")
	}
	in := netfw.Inputs{Network: name}
	n, found, err := nets.Inspect(ctx, name)
	if err != nil {
		return in, fmt.Errorf("inspect network %s: %w", name, err)
	}
	if found {
		in.NetworkExists = true
		in.NetworkSubnet, in.NetworkGateway, in.NetworkBridge, in.NetworkIPv6 = n.Subnet, n.Gateway, n.Bridge, n.IPv6
	}
	subnets, err := nets.Subnets(ctx)
	if err != nil {
		return in, fmt.Errorf("list networks: %w", err)
	}
	in.UsedPrefixes = append(subnets, host.Routes()...)
	host.DNS(&in)
	in.HostAddrs = host.Addrs()
	return in, nil
}
