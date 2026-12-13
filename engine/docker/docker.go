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
	"slices"
	"strconv"

	"github.com/docker/docker/api/types/blkiodev"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	dockerclient "github.com/docker/docker/client"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/engine"
)

// Docker is an engine.Engine over the Docker Engine API.
type Docker struct{ c *dockerclient.Client }

var (
	_ engine.Engine     = (*Docker)(nil)
	_ engine.FileReader = (*Docker)(nil)
	_ engine.Pider      = (*Docker)(nil)
	_ engine.AuthPuller = (*Docker)(nil)
)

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

// networkMode: another container's namespace (Share) or c.Network.
func networkMode(c engine.Container) container.NetworkMode {
	if c.Share != "" {
		return container.NetworkMode("container:" + c.Share)
	}
	return container.NetworkMode(c.Network)
}

// extraHosts: Docker's "name:addr" (split at the first colon, so IPv6 works).
func extraHosts(hs []sandbox.HostEntry) []string {
	var out []string
	for _, h := range hs {
		out = append(out, h.Name+":"+h.Addr)
	}
	return out
}

// Log caps: a chatty sandbox must not fill the daemon's disk.
var logConfig = container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "20m", "max-file": "2"}}

// hostConfig: runtime, network, limits, mounts. No privilege can be gained
// inside (no-new-privileges) unless c.PrivilegeGain; capabilities stay Docker's default set, which
// the runtime confines (sysbox's user namespace, gVisor's kernel, kata's VM)
// and which an inner dockerd needs. Restarts are off: the caller decides.
func hostConfig(c engine.Container) *container.HostConfig {
	init := c.TinyInit
	hc := &container.HostConfig{
		Runtime:        c.Runtime,
		NetworkMode:    networkMode(c),
		Init:           &init,
		ReadonlyRootfs: c.ReadOnly,
		SecurityOpt:    noNewPrivileges(c.PrivilegeGain),
		RestartPolicy:  container.RestartPolicy{Name: container.RestartPolicyDisabled},
		LogConfig:      logConfig,
		Mounts:         append(bindMounts(c.Mounts), namedVolumes(c.Volumes)...),
		DNS:            c.DNS,
		ExtraHosts:     extraHosts(c.Hosts),
	}
	applyLimits(&hc.Resources, c.Limits)
	applyFS(hc, c.FS)
	applySecurity(hc, c)
	return hc
}

// applySecurity: the backend's relaxations (engine.Security). Docker's
// device cgroup stays: no host block device is visible or creatable.
func applySecurity(hc *container.HostConfig, c engine.Container) {
	s := c.Security
	hc.CapAdd, hc.CapDrop = slices.Clone(s.CapAdd), slices.Clone(s.CapDrop)
	if s.Unconfined {
		hc.SecurityOpt = append(hc.SecurityOpt, "seccomp=unconfined", "apparmor=unconfined")
		// the CLI's --security-opt systempaths=unconfined; FS.ReadOnlyPaths
		// stay read-only
		hc.MaskedPaths = []string{}
		hc.ReadonlyPaths = append([]string{}, c.FS.ReadOnlyPaths...)
	}
	for _, t := range s.Scratch {
		if !slices.ContainsFunc(hc.Mounts, func(m mount.Mount) bool { return m.Target == t }) {
			hc.Mounts = append([]mount.Mount{{Type: mount.TypeVolume, Target: t}}, hc.Mounts...)
		}
	}
}

func noNewPrivileges(gain bool) []string {
	if gain {
		return nil
	}
	return []string{"no-new-privileges:true"}
}

// applyFS: tmpfs /tmp, shm size and read-only paths (gha-scaleset
// applySandbox); zero values leave Docker's defaults.
func applyFS(hc *container.HostConfig, fs sandbox.FS) {
	if fs.TmpBytes > 0 {
		opt := "rw,nosuid,nodev,size=" + strconv.FormatInt(fs.TmpBytes>>10, 10) + "k,mode=1777"
		if fs.TmpNoexec {
			opt += ",noexec"
		}
		hc.Tmpfs = map[string]string{"/tmp": opt}
	}
	hc.ShmSize = fs.ShmBytes
	if len(fs.ReadOnlyPaths) > 0 {
		// setting the field replaces Docker's defaults: keep them listed
		hc.ReadonlyPaths = append(slices.Clone(dockerReadonlyPaths), fs.ReadOnlyPaths...)
	}
}

// dockerReadonlyPaths are Docker's default read-only paths (moby
// oci.DefaultSpec), kept when paths are added.
var dockerReadonlyPaths = []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger"}

func applyLimits(r *container.Resources, l sandbox.Limits) {
	r.NanoCPUs = l.CPUMillis * 1_000_000
	if l.MemoryBytes > 0 {
		r.Memory, r.MemorySwap = l.MemoryBytes, l.MemoryBytes // no swap beyond the limit
	}
	if l.Pids > 0 {
		pids := l.Pids
		r.PidsLimit = &pids
	}
	r.CPUShares = l.CPUShares
	r.MemoryReservation = l.MemoryLowBytes // memory.low on cgroup v2
	r.BlkioWeight = l.IOWeight
	r.CgroupParent = l.Parent
	if io := l.IO; io.Set() {
		r.BlkioDeviceReadBps = throttle(io.Device, io.ReadBps)
		r.BlkioDeviceWriteBps = throttle(io.Device, io.WriteBps)
		r.BlkioDeviceReadIOps = throttle(io.Device, io.ReadIOPS)
		r.BlkioDeviceWriteIOps = throttle(io.Device, io.WriteIOPS)
	}
}

// throttle is a one-device throttle list, nil for rate 0 (unlimited).
func throttle(dev string, rate uint64) []*blkiodev.ThrottleDevice {
	if rate == 0 {
		return nil
	}
	return []*blkiodev.ThrottleDevice{{Path: "/dev/block/" + dev, Rate: rate}}
}

func bindMounts(ms []sandbox.Mount) []mount.Mount {
	var out []mount.Mount
	for _, m := range ms {
		bm := mount.Mount{Type: mount.TypeBind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly}
		if m.Receive {
			bm.BindOptions = &mount.BindOptions{Propagation: mount.PropagationRSlave}
		}
		out = append(out, bm)
	}
	return out
}
