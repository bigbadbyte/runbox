// Package runtime starts and removes per-job runner containers via the Docker API.
package runtime

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/docker/docker/api/types/blkiodev"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"
)

// Labels put on every runner container so leftovers can be found after a restart.
const (
	LabelManaged  = "io.bbb.gha-scaleset.managed"
	LabelScaleSet = "io.bbb.gha-scaleset.scaleset"
	LabelRunner   = "io.bbb.gha-scaleset.runner"
	// LabelOwner = "<profile>/<scale set name>": the unit of ownership. Each
	// profile's scaler only lists/removes containers carrying its own owner key.
	LabelOwner = "io.bbb.gha-scaleset.owner"
	// LabelProfile is informational (docker ps --filter label=...profile=gloss).
	LabelProfile = "io.bbb.gha-scaleset.profile"
	// LabelCacheToken carries the runner's registry cache token so a
	// restarted daemon can re-register its adopted runners (rfc GHA-006).
	// Visible to Docker API users only, who are root-equivalent anyway.
	LabelCacheToken = "io.bbb.gha-scaleset.registry-cache-token"
	// labelCacheTokenOld: runners started by < 0.6.0 (read only, so a daemon
	// upgrade re-registers their tokens).
	labelCacheTokenOld = "io.bbb.gha-scaleset.gateway-token"
)

// OwnerKey builds the ownership key for a profile's scale set.
func OwnerKey(profile, scaleSet string) string { return profile + "/" + scaleSet }

// legacyOwner maps containers created before profiles existed (no owner label)
// to the default profile, so an upgrade adopts its own running runners.
func ownerOf(labels map[string]string) string {
	if o := labels[LabelOwner]; o != "" {
		return o
	}
	if labels[LabelManaged] == "true" && labels[LabelScaleSet] != "" {
		return OwnerKey("default", labels[LabelScaleSet])
	}
	return ""
}

// Spec describes one runner container. Its fields are grouped into embedded
// sub-structs (SpecIdentity, ResourceLimits, IOLimits); the promoted field
// names (spec.Name, spec.CPUs, Spec{IODev: ...}) work as if declared here.
type Spec struct {
	SpecIdentity
	Image   string
	Runtime string
	Network string
	ResourceLimits
	IOLimits
	// Disk: host dirs on a capped disk image for the runner's own
	// /var/lib/docker and work dir ("" = not capped).
	DiskDocker, DiskWork string
	// Mounts: volumes bind-mounted at container start (shared + extra volumes).
	Mounts []VolumeMount
	// JobSlots: per-runner slots of per-job volumes (repo, workflow), mounted
	// rslave so the directory attached on JobStarted propagates in.
	JobSlots       []JobSlot
	RegistryMirror string
	// RegistryCache: registry cache client config for this runner (empty URL = none).
	RegistryCache CacheSpec
	// Env: CI-driver registration env (e.g. ACTIONS_RUNNER_INPUT_JITCONFIG).
	Env map[string]string
	// Entrypoint overrides the image entrypoint (diagnostics only; empty = image default).
	Entrypoint []string
	// DNS: servers the runner (and, via GHA_RUNNER_DNS, its own dockerd's
	// containers) resolve through, in order; empty = Docker's default (rfc GHA-018).
	DNS []string
}

// SpecIdentity names a runner container and its owning profile / scale set.
type SpecIdentity struct {
	Name     string
	Owner    string // OwnerKey(profile, scale set)
	Profile  string
	ScaleSet string
}

// ResourceLimits are the CPU / memory / pids caps and floors of a runner.
type ResourceLimits struct {
	CPUs      float64
	MemoryMB  int64
	PidsLimit int64
	// CgroupParent: systemd slice the runner runs in (rfc GHA-009 limits),
	// e.g. gha-runners-default.slice. "" = Docker's default.
	CgroupParent string
	// Floors (rfc GHA-011): CPUShares -> cpu.weight (1024 per guaranteed
	// CPU, 0 = Docker default), MemoryLowMB -> memory.low (0 = none).
	CPUShares   int64
	MemoryLowMB int64
}

// IOLimits are block IO limits on device IODev ("major:minor"); 0 =
// unlimited/default.
type IOLimits struct {
	IODev                   string
	IOReadBps, IOWriteBps   uint64
	IOReadIOPS, IOWriteIOPS uint64
	IOWeight                uint16
}

// CacheSpec is what a runner needs to use the registry cache.
type CacheSpec struct {
	URL        string   // http://<gateway ip>:<port>
	Token      string   // this runner's token
	Registries []string // registries routed through the registry cache
}

// VolumeMount is a bind mount applied at container start. Source may be a
// staging mount prepared by Stager (to apply noexec), or the host path itself.
type VolumeMount struct {
	Source   string
	Target   string
	ReadOnly bool
	Env      string // optional env var exported with Target (e.g. RUNNER_SHARED_DIR)
}

// JobSlot is one per-job volume's slot for a runner.
type JobSlot struct {
	Kind  string // "repo" | "workflow" -> env RUNNER_<KIND>_DIR
	Slot  string // host slot directory
	Mount string // mount point inside the runner
}

// Container is a managed runner container as seen by List.
type Container struct {
	ID      string
	Name    string
	Running bool
	Created time.Time
	// CacheToken is the runner's registry cache token ("" = none).
	CacheToken string
}

// Runtime is what the scaler needs from a container engine. Implemented by Docker
// and by a fake in tests. It is the composition of the role interfaces below,
// so consumers needing less can depend on just one of them.
type Runtime interface {
	Lifecycle
	Inventory
	Inspector
}

// Lifecycle starts, removes and waits for runner containers.
type Lifecycle interface {
	Start(ctx context.Context, s Spec) (id string, err error)
	// Remove must refuse containers not owned by owner (see OwnerKey).
	Remove(ctx context.Context, id, owner string) error
	// Wait returns when the container exits (or ctx ends).
	Wait(ctx context.Context, id string) error
}

// Inventory enumerates managed runner containers.
type Inventory interface {
	// List returns all containers owned by owner.
	List(ctx context.Context, owner string) ([]Container, error)
	// CountManaged returns all running managed runner containers (all profiles).
	CountManaged(ctx context.Context) (int, error)
}

// Inspector looks inside a single runner container.
type Inspector interface {
	// Pid returns the host pid of the container's init process (0 if not running).
	Pid(ctx context.Context, id string) (int, error)
	// ReadFile returns a small file from a container (running or exited).
	ReadFile(ctx context.Context, id, path string) ([]byte, error)
}

// Docker implements Runtime on the local Docker Engine.
type Docker struct{ c *dockerclient.Client }

// NewDocker connects using DOCKER_HOST or the default socket. Extra client
// options are applied after those defaults (tests point the client at a fake
// Engine API with dockerclient.WithHost / WithVersion); production callers
// pass none.
func NewDocker(opts ...dockerclient.Opt) (*Docker, error) {
	base := []dockerclient.Opt{dockerclient.FromEnv, dockerclient.WithAPIVersionNegotiation()}
	c, err := dockerclient.NewClientWithOpts(append(base, opts...)...)
	if err != nil {
		return nil, err
	}
	return &Docker{c: c}, nil
}

// Preflight verifies the runtime, network and image exist before any job is accepted.
func (d *Docker) Preflight(ctx context.Context, runtimeName, network, img string, pull bool) error {
	info, err := d.c.Info(ctx)
	if err != nil {
		return fmt.Errorf("docker info: %w", err)
	}
	if _, ok := info.Runtimes[runtimeName]; !ok {
		names := make([]string, 0, len(info.Runtimes))
		for n := range info.Runtimes {
			names = append(names, n)
		}
		return fmt.Errorf("docker runtime %q not registered (have: %s); install sysbox", runtimeName, strings.Join(names, ", "))
	}
	if _, err := d.c.NetworkInspect(ctx, network, networkInspectOptions()); err != nil {
		return fmt.Errorf("docker network %q: %w (run deploy/setup-network.sh)", network, err)
	}
	if pull {
		rc, err := d.c.ImagePull(ctx, img, image.PullOptions{})
		if err != nil {
			return fmt.Errorf("pull %s: %w", img, err)
		}
		_, _ = io.Copy(io.Discard, rc)
		rc.Close()
	}
	if _, err := d.c.ImageInspect(ctx, img); err != nil {
		return fmt.Errorf("runner image %s not present: %w", img, err)
	}
	return nil
}

// LabelContract is the image label declaring which CI driver contract the image
// implements, e.g. "github/v1". Drivers refuse images with a different one.
const LabelContract = "io.bbb.gha-scaleset.contract"

// CheckContract verifies the image declares the driver's contract. An image
// without the label is accepted with no check (custom images), so existing
// setups keep working; a DIFFERENT contract is an error.
func (d *Docker) CheckContract(ctx context.Context, img, want string) error {
	if want == "" {
		return nil
	}
	insp, err := d.c.ImageInspect(ctx, img)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", img, err)
	}
	got := ""
	if insp.Config != nil {
		got = insp.Config.Labels[LabelContract]
	}
	if got != "" && got != want {
		return fmt.Errorf("runner image %s implements %q, but the driver needs %q", img, got, want)
	}
	return nil
}

// Start creates and starts a runner container. The container is NOT auto-removed by
// Docker, so its exit can be observed; the scaler removes it.
func (d *Docker) Start(ctx context.Context, s Spec) (string, error) {
	created, err := d.c.ContainerCreate(ctx, containerConfig(s), hostConfig(s), nil, nil, s.Name)
	if err != nil {
		return "", fmt.Errorf("create %s: %w", s.Name, err)
	}
	if err := d.c.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		_ = d.Remove(context.WithoutCancel(ctx), created.ID, s.Owner)
		return "", fmt.Errorf("start %s: %w", s.Name, err)
	}
	return created.ID, nil
}

// containerConfig builds the container config: image, hostname, env and the
// ownership labels.
func containerConfig(s Spec) *container.Config {
	cfg := &container.Config{
		Entrypoint: s.Entrypoint,
		Image:      s.Image,
		Hostname:   s.Name,
		Env:        containerEnv(s),
		Labels: map[string]string{
			LabelManaged:  "true",
			LabelOwner:    s.Owner,
			LabelProfile:  s.Profile,
			LabelScaleSet: s.ScaleSet,
			LabelRunner:   s.Name,
		},
	}
	if s.RegistryCache.Token != "" {
		cfg.Labels[LabelCacheToken] = s.RegistryCache.Token
	}
	return cfg
}

// containerEnv builds the runner env in a fixed order: driver env (sorted by
// key), registry mirror, registry cache, volume env, job slot env.
func containerEnv(s Spec) []string {
	var env []string
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+s.Env[k])
	}
	if s.RegistryMirror != "" {
		env = append(env, "DOCKERD_REGISTRY_MIRROR="+s.RegistryMirror)
	}
	env = append(env, registryCacheEnv(s.RegistryCache)...)
	for _, vm := range s.Mounts {
		if vm.Env != "" {
			env = append(env, vm.Env+"="+vm.Target)
		}
	}
	env = append(env, jobSlotEnv(s.JobSlots)...)
	if len(s.DNS) > 0 {
		// read by the entrypoint: "dns" in the runner's own daemon.json
		env = append(env, "GHA_RUNNER_DNS="+strings.Join(s.DNS, ","))
	}
	return env
}

// registryCacheEnv returns the registry cache client env, or nil unless URL,
// token and registries are all set.
func registryCacheEnv(g CacheSpec) []string {
	if g.URL == "" || g.Token == "" || len(g.Registries) == 0 {
		return nil
	}
	return []string{"GHA_REGISTRY_CACHE_URL=" + g.URL, "GHA_REGISTRY_CACHE_TOKEN=" + g.Token,
		"GHA_REGISTRY_CACHE_REGISTRIES=" + strings.Join(g.Registries, ","),
		// runner images built before 0.6.0 read the old names
		"GHA_GATEWAY_URL=" + g.URL, "GHA_GATEWAY_TOKEN=" + g.Token,
		"GHA_GATEWAY_REGISTRIES=" + strings.Join(g.Registries, ",")}
}

// jobSlotEnv returns RUNNER_<KIND>_DIR per job slot plus
// GHA_SCALESET_JOB_MOUNTS listing all slot mounts (nil without slots).
func jobSlotEnv(slots []JobSlot) []string {
	var env, waitFor []string
	for _, js := range slots {
		env = append(env, "RUNNER_"+strings.ToUpper(js.Kind)+"_DIR="+js.Mount)
		waitFor = append(waitFor, js.Mount)
	}
	if len(waitFor) > 0 {
		// read by the job-started hook: mounts that must be attached before step 1
		env = append(env, "GHA_SCALESET_JOB_MOUNTS="+strings.Join(waitFor, ":"))
	}
	return env
}

// hostConfig builds the unprivileged host config: runtime, network, resource
// and IO limits, logging and bind mounts.
func hostConfig(s Spec) *container.HostConfig {
	hc := &container.HostConfig{
		Runtime:     s.Runtime,
		NetworkMode: container.NetworkMode(s.Network),
		// Never privileged, never the host docker socket, no host namespaces.
		Privileged: false,
		Resources: container.Resources{
			NanoCPUs:     int64(s.CPUs * 1e9),
			Memory:       s.MemoryMB * 1024 * 1024,
			MemorySwap:   s.MemoryMB * 1024 * 1024, // no swap beyond the limit
			PidsLimit:    &s.PidsLimit,
			CgroupParent: s.CgroupParent,
			CPUShares:    s.CPUShares,
			// memory.low: protected from reclaim up to this
			MemoryReservation: s.MemoryLowMB * 1024 * 1024,
		},
		DNS:           s.DNS,
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
		LogConfig: container.LogConfig{
			Type:   "json-file",
			Config: map[string]string{"max-size": "20m", "max-file": "2"},
		},
	}
	applyIOLimits(&hc.Resources, s.IOLimits)
	hc.Mounts = bindMounts(s)
	return hc
}

// applyIOLimits sets the blkio throttles (only with a device) and weight;
// zero values leave Docker's defaults.
func applyIOLimits(r *container.Resources, l IOLimits) {
	if l.IODev != "" {
		r.BlkioDeviceReadBps = throttle(l.IODev, l.IOReadBps)
		r.BlkioDeviceWriteBps = throttle(l.IODev, l.IOWriteBps)
		r.BlkioDeviceReadIOps = throttle(l.IODev, l.IOReadIOPS)
		r.BlkioDeviceWriteIOps = throttle(l.IODev, l.IOWriteIOPS)
	}
	if l.IOWeight > 0 {
		r.BlkioWeight = l.IOWeight
	}
}

// throttle returns a one-device throttle list, or nil for rate 0 (unlimited).
func throttle(dev string, rate uint64) []*blkiodev.ThrottleDevice {
	if rate == 0 {
		return nil
	}
	return []*blkiodev.ThrottleDevice{{Path: devPath(dev), Rate: rate}}
}

// bindMounts returns the container's bind mounts in order: capped disk dirs,
// volumes, then job slots (rslave).
func bindMounts(s Spec) []mount.Mount {
	var ms []mount.Mount
	if s.DiskDocker != "" {
		ms = append(ms, mount.Mount{Type: mount.TypeBind, Source: s.DiskDocker, Target: "/var/lib/docker"})
	}
	if s.DiskWork != "" {
		ms = append(ms, mount.Mount{Type: mount.TypeBind, Source: s.DiskWork, Target: "/home/runner/_work"})
	}
	for _, vm := range s.Mounts {
		ms = append(ms, mount.Mount{Type: mount.TypeBind, Source: vm.Source, Target: vm.Target, ReadOnly: vm.ReadOnly})
	}
	for _, js := range s.JobSlots {
		// rslave: the directory mounted onto the slot later (on JobStarted) shows up inside.
		ms = append(ms, mount.Mount{Type: mount.TypeBind, Source: js.Slot, Target: js.Mount,
			BindOptions: &mount.BindOptions{Propagation: mount.PropagationRSlave}})
	}
	return ms
}

// Remove force-removes a runner container and its anonymous volumes. Missing is not
// an error. It refuses to touch any container that does not carry the managed label
// for owner, so a bad ID can never take down an unrelated (production) container
// or another profile's runner.
func (d *Docker) Remove(ctx context.Context, id, owner string) error {
	insp, err := d.c.ContainerInspect(ctx, id)
	if err != nil {
		if errdefs.IsNotFound(err) {
			return nil
		}
		return err
	}
	if insp.Config == nil || insp.Config.Labels[LabelManaged] != "true" || ownerOf(insp.Config.Labels) != owner {
		return fmt.Errorf("refusing to remove %s (%s): not a runner container of %s", short(id), insp.Name, owner)
	}
	err = d.c.ContainerRemove(ctx, id, container.RemoveOptions{Force: true, RemoveVolumes: true})
	if err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	return nil
}

// List returns managed containers owned by owner.
func (d *Docker) List(ctx context.Context, owner string) ([]Container, error) {
	f := filters.NewArgs(filters.Arg("label", LabelManaged+"=true"))
	cs, err := d.c.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(cs))
	for _, c := range cs {
		if ownerOf(c.Labels) != owner {
			continue
		}
		name := c.Labels[LabelRunner]
		if name == "" && len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		out = append(out, Container{
			ID:         c.ID,
			Name:       name,
			Running:    c.State == "running",
			Created:    time.Unix(c.Created, 0),
			CacheToken: firstNonEmpty(c.Labels[LabelCacheToken], c.Labels[labelCacheTokenOld]),
		})
	}
	return out, nil
}

// ContainerIP returns the container's IPv4 address on network (rfc
// GHA-018: the DNS forwarder knows runners by address).
func (d *Docker) ContainerIP(ctx context.Context, id, network string) (netip.Addr, error) {
	insp, err := d.c.ContainerInspect(ctx, id)
	if err != nil {
		return netip.Addr{}, err
	}
	if insp.NetworkSettings != nil {
		if ep, ok := insp.NetworkSettings.Networks[network]; ok && ep != nil {
			if ip, err := netip.ParseAddr(ep.IPAddress); err == nil {
				return ip, nil
			}
		}
	}
	return netip.Addr{}, fmt.Errorf("container %s has no address on network %s", short(id), network)
}

// Pid returns the host pid of the container's init process.
func (d *Docker) Pid(ctx context.Context, id string) (int, error) {
	insp, err := d.c.ContainerInspect(ctx, id)
	if err != nil {
		return 0, err
	}
	if insp.State == nil || !insp.State.Running {
		return 0, fmt.Errorf("container %s is not running", short(id))
	}
	return insp.State.Pid, nil
}

// CountManaged counts running managed runner containers across all profiles.
func (d *Docker) CountManaged(ctx context.Context) (int, error) {
	f := filters.NewArgs(filters.Arg("label", LabelManaged+"=true"), filters.Arg("status", "running"))
	cs, err := d.c.ContainerList(ctx, container.ListOptions{Filters: f})
	if err != nil {
		return 0, err
	}
	return len(cs), nil
}

// Wait blocks until the container stops.
func (d *Docker) Wait(ctx context.Context, id string) error {
	okC, errC := d.c.ContainerWait(ctx, id, container.WaitConditionNotRunning)
	select {
	case <-okC:
		return nil
	case err := <-errC:
		if errdefs.IsNotFound(err) {
			return nil
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrNotFound is returned by fakes for missing containers.
var ErrNotFound = errors.New("container not found")

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// devPath turns "major:minor" into the /dev/block/<maj:min> path Docker
// accepts for blkio limits.
func devPath(majmin string) string { return "/dev/block/" + majmin }

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// ReadFile copies one small file out of a container via the Docker API (works
// on exited containers, needs no capabilities). Max 1 MiB.
func (d *Docker) ReadFile(ctx context.Context, id, path string) ([]byte, error) {
	rc, _, err := d.c.CopyFromContainer(ctx, id, path)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	if _, err := tr.Next(); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(tr, 1<<20))
}
