// Package dockernet is netsetup.Networks over the Docker Engine API
// (ported from gha-scaleset internal/runtime/docker/network.go).
package dockernet

import (
	"context"
	"fmt"
	"net"
	"net/netip"

	"github.com/docker/docker/api/types/network"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"

	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup"
)

// LabelManaged marks networks gha-scaleset (and this adapter) created; the
// same label, so either tool adopts the other's network.
// A named install sets its own (RFC 002).
var LabelManaged = "io.bbb.gha-scaleset.managed"

// Docker is netsetup.Networks over a Docker client.
type Docker struct{ c *dockerclient.Client }

var _ netsetup.Networks = (*Docker)(nil)

// New connects using DOCKER_HOST or the default socket; extra options are
// for tests.
func New(opts ...dockerclient.Opt) (*Docker, error) {
	base := []dockerclient.Opt{dockerclient.FromEnv, dockerclient.WithAPIVersionNegotiation()}
	c, err := dockerclient.NewClientWithOpts(append(base, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	return &Docker{c: c}, nil
}

// Close releases the client.
func (d *Docker) Close() error { return d.c.Close() }

// Inspect implements netsetup.Networks: the first IPv4 subnet, the bridge
// name (bridge driver only) and the IPv6 setting.
func (d *Docker) Inspect(ctx context.Context, name string) (netsetup.Network, bool, error) {
	n, err := d.c.NetworkInspect(ctx, name, network.InspectOptions{})
	if errdefs.IsNotFound(err) {
		return netsetup.Network{}, false, nil
	}
	if err != nil {
		return netsetup.Network{}, false, err
	}
	var out netsetup.Network
	for _, c := range n.IPAM.Config {
		if ip, _, err := net.ParseCIDR(c.Subnet); err == nil && ip.To4() != nil {
			out.Subnet, out.Gateway = c.Subnet, c.Gateway
			break
		}
	}
	if n.Driver == "bridge" {
		out.Bridge = n.Options["com.docker.network.bridge.name"]
		if out.Bridge == "" && len(n.ID) >= 12 {
			out.Bridge = "br-" + n.ID[:12] // docker's default bridge name
		}
	}
	out.IPv6 = n.EnableIPv6
	return out, true, nil
}

// Subnets implements netsetup.Networks.
func (d *Docker) Subnets(ctx context.Context) ([]string, error) {
	nets, err := d.c.NetworkList(ctx, network.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, nw := range nets {
		for _, c := range nw.IPAM.Config {
			out = append(out, c.Subnet)
		}
	}
	return out, nil
}

// Create implements netsetup.Networks: a bridge without inter-container
// traffic or IPv6, labelled managed.
func (d *Docker) Create(ctx context.Context, h netfw.Host) error {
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

// ContainerIP returns a container's IPv4 address on the named network.
func (d *Docker) ContainerIP(ctx context.Context, id, name string) (netip.Addr, error) {
	c, err := d.c.ContainerInspect(ctx, id)
	if err != nil {
		return netip.Addr{}, err
	}
	if c.NetworkSettings == nil || c.NetworkSettings.Networks[name] == nil {
		return netip.Addr{}, fmt.Errorf("container %s is not on network %s", id, name)
	}
	ip, err := netip.ParseAddr(c.NetworkSettings.Networks[name].IPAddress)
	if err != nil || !ip.Is4() {
		return netip.Addr{}, fmt.Errorf("container %s has no IPv4 address on %s", id, name)
	}
	return ip, nil
}
