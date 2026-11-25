// Package docker is the Docker Engine API adapter for the engine port
// (RFC 057 Phase 3; ported from gha-scaleset internal/runtime/docker). It is
// its own module so the Docker client's dependencies stay out of the core
// sandbox module and its callers.
//
// The adapter applies no ownership policy (engine.Backend checks labels
// before every change). It never sets privileged mode, capabilities, host
// namespaces other than the network, or the engine socket: the port has no
// fields for them.
package docker

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	dockerclient "github.com/docker/docker/client"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Docker is an engine.Engine over the Docker Engine API.
type Docker struct{ c *dockerclient.Client }

var _ engine.Engine = (*Docker)(nil)

// New connects using DOCKER_HOST or the default socket, negotiating the API
// version. Extra options are applied after those (tests point the client at
// a fake Engine API); production callers pass none.
func New(opts ...dockerclient.Opt) (*Docker, error) {
	base := []dockerclient.Opt{dockerclient.FromEnv, dockerclient.WithAPIVersionNegotiation()}
	c, err := dockerclient.NewClientWithOpts(append(base, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	return &Docker{c: c}, nil
}

// Close releases the client's connections.
func (d *Docker) Close() error { return d.c.Close() }

// Run implements engine.Containers: create, then start; a container that
// fails to start is removed again.
func (d *Docker) Run(ctx context.Context, c engine.Container) (string, error) {
	created, err := d.c.ContainerCreate(ctx, containerConfig(c), hostConfig(c), nil, nil, c.Name)
	if err != nil {
		return "", fmt.Errorf("create %s: %w", c.Name, notFound(err))
	}
	if err := d.c.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		_ = d.Remove(context.WithoutCancel(ctx), created.ID)
		return "", fmt.Errorf("start %s: %w", c.Name, err)
	}
	return created.ID, nil
}

func containerConfig(c engine.Container) *container.Config {
	return &container.Config{
		Image: c.Image, Entrypoint: c.Init, Env: c.Env, Hostname: c.Hostname, Labels: c.Labels,
	}
}

// Log caps: a chatty sandbox must not fill the daemon's disk.
var logConfig = container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "20m", "max-file": "2"}}

// hostConfig: runtime, network, limits, mounts. No privilege can be gained
// inside (no-new-privileges); capabilities stay Docker's default set, which
// the runtime confines (sysbox's user namespace, gVisor's kernel, kata's VM)
// and which an inner dockerd needs. Restarts are off: the caller decides.
func hostConfig(c engine.Container) *container.HostConfig {
	init := c.TinyInit
	hc := &container.HostConfig{
		Runtime:        c.Runtime,
		NetworkMode:    container.NetworkMode(c.Network),
		Init:           &init,
		ReadonlyRootfs: c.ReadOnly,
		SecurityOpt:    []string{"no-new-privileges:true"},
		RestartPolicy:  container.RestartPolicy{Name: container.RestartPolicyDisabled},
		LogConfig:      logConfig,
		Mounts:         bindMounts(c.Mounts),
	}
	applyLimits(&hc.Resources, c.Limits)
	return hc
}

func applyLimits(r *container.Resources, l sandbox.Limits) {
	r.NanoCPUs = l.CPUMillis * 1_000_000
	if l.MemoryBytes > 0 {
		r.Memory, r.MemorySwap = l.MemoryBytes, l.MemoryBytes // no swap beyond the limit
	}
	if l.Pids > 0 {
		pids := l.Pids
		r.PidsLimit = &pids
	}
}

func bindMounts(ms []sandbox.Mount) []mount.Mount {
	var out []mount.Mount
	for _, m := range ms {
		out = append(out, mount.Mount{Type: mount.TypeBind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	return out
}
