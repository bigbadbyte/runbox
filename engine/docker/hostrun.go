package docker

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

var (
	_ engine.ImageExporter = (*Docker)(nil)
	_ engine.Networker     = (*Docker)(nil)
)

// ImageConfig implements engine.ImageExporter.
func (d *Docker) ImageConfig(ctx context.Context, ref string) (engine.ImageConfig, error) {
	insp, err := d.c.ImageInspect(ctx, ref)
	if err != nil {
		return engine.ImageConfig{}, fmt.Errorf("inspect %s: %w", ref, notFound(err))
	}
	ic := engine.ImageConfig{ID: insp.ID}
	if c := insp.Config; c != nil {
		ic.Env, ic.Entrypoint, ic.Cmd, ic.Labels = c.Env, c.Entrypoint, c.Cmd, c.Labels
	}
	return ic, nil
}

// exportEntrypoint is the never-started export container's command.
var exportEntrypoint = []string{"/bin/true"}

// ExportImage implements engine.ImageExporter: the flattened root
// filesystem through a created (never started) container, removed after
// (gha-scaleset's ExportImage).
func (d *Docker) ExportImage(ctx context.Context, ref string, w io.Writer) error {
	created, err := d.c.ContainerCreate(ctx, &container.Config{Image: ref, Entrypoint: exportEntrypoint},
		&container.HostConfig{NetworkMode: "none"}, nil, nil, "")
	if err != nil {
		return fmt.Errorf("create export container for %s: %w", ref, notFound(err))
	}
	defer func() { _ = d.Remove(context.WithoutCancel(ctx), created.ID) }()
	rc, err := d.c.ContainerExport(ctx, created.ID)
	if err != nil {
		return fmt.Errorf("export %s: %w", ref, err)
	}
	defer rc.Close()
	if _, err := io.Copy(w, rc); err != nil {
		return fmt.Errorf("export %s: %w", ref, err)
	}
	return nil
}

// ContainerIP implements engine.Networker.
func (d *Docker) ContainerIP(ctx context.Context, id, nw string) (netip.Addr, error) {
	insp, err := d.c.ContainerInspect(ctx, id)
	if err != nil {
		return netip.Addr{}, notFound(err)
	}
	if insp.NetworkSettings != nil {
		if ep, ok := insp.NetworkSettings.Networks[nw]; ok && ep != nil {
			if ip, err := netip.ParseAddr(ep.IPAddress); err == nil {
				return ip, nil
			}
		}
	}
	return netip.Addr{}, fmt.Errorf("container %s has no address on network %s", id, nw)
}

// NetworkConfig implements engine.Networker: the first IPv4 subnet's
// gateway and prefix length.
func (d *Docker) NetworkConfig(ctx context.Context, name string) (netip.Addr, int, error) {
	n, err := d.c.NetworkInspect(ctx, name, network.InspectOptions{})
	if err != nil {
		return netip.Addr{}, 0, fmt.Errorf("inspect network %s: %w", name, notFound(err))
	}
	for _, c := range n.IPAM.Config {
		ip, ipnet, err := net.ParseCIDR(c.Subnet)
		if err != nil || ip.To4() == nil {
			continue
		}
		gw, err := netip.ParseAddr(c.Gateway)
		if err != nil {
			return netip.Addr{}, 0, fmt.Errorf("network %s gateway %q: %w", name, c.Gateway, err)
		}
		ones, _ := ipnet.Mask.Size()
		return gw, ones, nil
	}
	return netip.Addr{}, 0, fmt.Errorf("network %s has no IPv4 subnet", name)
}
