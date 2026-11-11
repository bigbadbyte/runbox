// Runtime-neutral runner description and ownership labels (rfc GHA-022).
package runtime

import (
	"context"
	"errors"
	"time"
)

// OwnerKey builds the ownership key for a profile's scale set.
func OwnerKey(profile, scaleSet string) string { return profile + "/" + scaleSet }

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

// ErrNotFound is returned by fakes for missing containers.
var ErrNotFound = errors.New("container not found")
