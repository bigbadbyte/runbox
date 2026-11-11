package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"

	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/errdefs"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/netfw"
)

// GatherNetwork collects the host facts netfw.Detect needs (rfc GHA-009).
func (d *Docker) GatherNetwork(ctx context.Context, name string) (netfw.Inputs, error) {
	in := netfw.Inputs{Network: name}
	n, err := d.c.NetworkInspect(ctx, name, networkInspectOptions())
	switch {
	case err == nil:
		applyNetworkInspect(&in, n)
	case errdefs.IsNotFound(err):
	default:
		return in, fmt.Errorf("inspect network %s: %w", name, err)
	}
	nets, err := d.c.NetworkList(ctx, network.ListOptions{})
	if err != nil {
		return in, fmt.Errorf("list docker networks: %w", err)
	}
	for _, nw := range nets {
		for _, c := range nw.IPAM.Config {
			in.UsedPrefixes = append(in.UsedPrefixes, c.Subnet)
		}
	}
	in.UsedPrefixes = append(in.UsedPrefixes, hostRoutes()...)
	gatherHostDNS(&in)
	in.HostAddrs = append(in.HostAddrs, hostIPv4Addrs()...)
	return in, nil
}

// applyNetworkInspect records an existing runner network: its first IPv4
// subnet/gateway, bridge name (bridge driver only) and IPv6 setting.
func applyNetworkInspect(in *netfw.Inputs, n network.Inspect) {
	in.NetworkExists = true
	for _, c := range n.IPAM.Config {
		if ip := net.ParseIP(firstIP(c.Subnet)); ip != nil && ip.To4() != nil {
			in.NetworkSubnet, in.NetworkGateway = c.Subnet, c.Gateway
			break
		}
	}
	if n.Driver == "bridge" {
		in.NetworkBridge = n.Options["com.docker.network.bridge.name"]
		if in.NetworkBridge == "" && len(n.ID) >= 12 {
			in.NetworkBridge = "br-" + n.ID[:12] // docker's default bridge name
		}
	}
	in.NetworkIPv6 = n.EnableIPv6
}

// Host files read by gatherHostDNS (variables so tests can point them at
// fixtures).
var (
	resolvedConfPath = "/run/systemd/resolve/resolv.conf"
	resolvConfPath   = "/etc/resolv.conf"
	daemonJSONPath   = "/etc/docker/daemon.json"
)

// gatherHostDNS reads the host's resolver configs and Docker daemon DNS
// servers; unreadable files are skipped.
func gatherHostDNS(in *netfw.Inputs) {
	if b, err := os.ReadFile(resolvedConfPath); err == nil {
		in.ResolvedConf = string(b)
	}
	if b, err := os.ReadFile(resolvConfPath); err == nil {
		in.ResolvConf = string(b)
	}
	if b, err := os.ReadFile(daemonJSONPath); err == nil {
		var dj struct {
			DNS []string `json:"dns"`
		}
		if json.Unmarshal(b, &dj) == nil {
			in.DockerDaemonDNS = dj.DNS
		}
	}
}

// HostDNS returns the host's upstream DNS servers by the firewall's rule
// (netfw.HostDNS): what runners may reach on port 53, the DNS forwarder's
// "host" upstream and the runners' fallback (rfc GHA-018).
func HostDNS() []netip.Addr {
	var in netfw.Inputs
	gatherHostDNS(&in)
	return netfw.HostDNS(in.ResolvedConf, in.ResolvConf, in.DockerDaemonDNS)
}

// hostIPv4Addrs lists the host's IPv4 interface addresses (nil on error).
func hostIPv4Addrs() []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			out = append(out, ipn.IP.String())
		}
	}
	return out
}

func firstIP(cidr string) string {
	ip, _, err := net.ParseCIDR(cidr)
	if err != nil {
		return ""
	}
	return ip.String()
}

// CreateNetwork creates the runner bridge network (no inter-container
// traffic, labelled managed).
func (d *Docker) CreateNetwork(ctx context.Context, h netfw.Host) error {
	f := false
	_, err := d.c.NetworkCreate(ctx, h.Network, network.CreateOptions{
		Driver:     "bridge",
		EnableIPv6: &f,
		IPAM:       &network.IPAM{Config: []network.IPAMConfig{{Subnet: h.Subnet.String(), Gateway: h.Gateway.String()}}},
		Options: map[string]string{
			"com.docker.network.bridge.name":       h.Bridge,
			"com.docker.network.bridge.enable_icc": "false",
			"com.docker.network.driver.mtu":        "1500",
		},
		Labels: map[string]string{LabelManaged: "true"},
	})
	return err
}
