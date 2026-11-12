package docker

import (
	"context"
	"fmt"
	"net/netip"
	"sync"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
)

// Backend runs runners as Docker containers under one OCI runtime
// (rfc GHA-022). The Docker client is opened lazily, so registering the
// backend at init needs no Docker daemon.
type Backend struct {
	name     string // runner.runtime value
	ociName  string // Docker runtime name passed to the engine
	caps     runtime.Capabilities
	mu       sync.Mutex
	docker   *Docker
	dialOpts func() (*Docker, error)
}

// SysboxName is the default runtime: Docker + Sysbox.
const SysboxName = "sysbox-runc"

func init() {
	runtime.Register(NewBackend(SysboxName, "sysbox-runc", runtime.Capabilities{
		Isolation: runtime.IsolationContainerUserns, HostKernel: true, NestedDocker: true,
		// Sysbox's mount interception breaks a proc mount after pivot_root into
		// a fresh tmpfs (bwrap); see rfc GHA-017.
		NestedNamespaces: false,
		LiveVolumes:      true, StartVolumes: true, NoexecVolumes: true,
		DiskCap: true, Floors: true, IOLimits: true, Stats: true,
	}))
}

// NewBackend returns a Docker backend for one OCI runtime.
func NewBackend(name, ociName string, caps runtime.Capabilities) *Backend {
	return &Backend{name: name, ociName: ociName, caps: caps, dialOpts: func() (*Docker, error) { return NewDocker() }}
}

// Name implements runtime.Backend.
func (b *Backend) Name() string { return b.name }

// Capabilities implements runtime.Backend.
func (b *Backend) Capabilities() runtime.Capabilities { return b.caps }

// OCIRuntime is the Docker runtime name this backend starts containers with.
func (b *Backend) OCIRuntime() string { return b.ociName }

// Client returns the shared Docker client (opened on first use).
func (b *Backend) Client() (*Docker, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.docker != nil {
		return b.docker, nil
	}
	d, err := b.dialOpts()
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	b.docker = d
	return d, nil
}

// UseClient makes the backend use d (tests: a fake Engine API).
func (b *Backend) UseClient(d *Docker) {
	b.mu.Lock()
	b.docker = d
	b.mu.Unlock()
}

// Preflight implements runtime.Backend: OCI runtime registered, network and
// image present, image contract matches the CI driver.
func (b *Backend) Preflight(ctx context.Context, p runtime.PreflightSpec) error {
	d, err := b.Client()
	if err != nil {
		return err
	}
	if err := d.Preflight(ctx, b.ociName, p.Network, p.Image, p.Pull); err != nil {
		return err
	}
	return d.CheckContract(ctx, p.Image, p.Contract)
}

// Start implements runtime.Lifecycle under this backend's OCI runtime.
func (b *Backend) Start(ctx context.Context, s runtime.RunnerSpec) (runtime.Handle, error) {
	d, err := b.Client()
	if err != nil {
		return runtime.Handle{}, err
	}
	id, err := d.Start(ctx, b.ociName, s)
	if err != nil {
		return runtime.Handle{}, err
	}
	return b.handle(id), nil
}

// handle wraps a container id of this backend.
func (b *Backend) handle(id string) runtime.Handle { return runtime.Handle{Backend: b.name, ID: id} }

// Wait implements runtime.Lifecycle.
func (b *Backend) Wait(ctx context.Context, h runtime.Handle) error {
	return b.with(func(d *Docker) error { return d.Wait(ctx, h.ID) })
}

// Remove implements runtime.Lifecycle.
func (b *Backend) Remove(ctx context.Context, h runtime.Handle, owner string) error {
	return b.with(func(d *Docker) error { return d.Remove(ctx, h.ID, owner) })
}

// List implements runtime.Inventory.
func (b *Backend) List(ctx context.Context, owner string) ([]runtime.Container, error) {
	d, err := b.Client()
	if err != nil {
		return nil, err
	}
	cs, err := d.List(ctx, owner)
	for i := range cs {
		cs[i].Backend = b.name
	}
	return cs, err
}

// CountManaged implements runtime.Inventory.
func (b *Backend) CountManaged(ctx context.Context) (int, error) {
	d, err := b.Client()
	if err != nil {
		return 0, err
	}
	return d.CountManaged(ctx)
}

// ReadFile implements runtime.FileReader.
func (b *Backend) ReadFile(ctx context.Context, h runtime.Handle, path string) ([]byte, error) {
	d, err := b.Client()
	if err != nil {
		return nil, err
	}
	return d.ReadFile(ctx, h.ID, path)
}

// Pid implements runtime.PidSource (host-kernel containers).
func (b *Backend) Pid(ctx context.Context, h runtime.Handle) (int, error) {
	d, err := b.Client()
	if err != nil {
		return 0, err
	}
	return d.Pid(ctx, h.ID)
}

// Addr implements runtime.Addresser.
func (b *Backend) Addr(ctx context.Context, h runtime.Handle, network string) (netip.Addr, error) {
	d, err := b.Client()
	if err != nil {
		return netip.Addr{}, err
	}
	return d.ContainerIP(ctx, h.ID, network)
}

// Attacher implements runtime.VolumeAttacher: ID-mapped mounts into the
// container's user namespace (host kernel, Linux), resolved by its init pid.
func (b *Backend) Attacher(ctx context.Context, h runtime.Handle) (func(*runtime.JobVolume, string, []string) (string, error), error) {
	pid, err := b.Pid(ctx, h)
	if err != nil {
		return nil, err
	}
	return func(v *runtime.JobVolume, runner string, key []string) (string, error) {
		return v.Attach(runner, key, pid)
	}, nil
}

func (b *Backend) with(f func(*Docker) error) error {
	d, err := b.Client()
	if err != nil {
		return err
	}
	return f(d)
}

// Compile-time checks: the backend and its optional abilities.
var (
	_ runtime.Backend        = (*Backend)(nil)
	_ runtime.FileReader     = (*Backend)(nil)
	_ runtime.PidSource      = (*Backend)(nil)
	_ runtime.Addresser      = (*Backend)(nil)
	_ runtime.VolumeAttacher = (*Backend)(nil)
)
