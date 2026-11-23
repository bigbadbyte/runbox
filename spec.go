package sandbox

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// Network selects the sandbox's network namespace.
type Network string

const (
	// NetworkNone gives the sandbox its own loopback-only network (no egress).
	// It is the default.
	NetworkNone Network = "none"
	// NetworkHost shares the host network namespace.
	NetworkHost Network = "host"
)

// Mount binds a host directory into the sandbox.
type Mount struct {
	Source   string // absolute host path
	Target   string // absolute path inside the sandbox
	ReadOnly bool
}

// Limits bounds a sandbox's resources. Zero means unlimited.
type Limits struct {
	CPUMillis   int64 // milli-CPUs (1000 = one core)
	MemoryBytes int64 // memory limit, no swap
	Pids        int64 // maximum number of processes
}

// IsZero reports whether no limit is set.
func (l Limits) IsZero() bool { return l == Limits{} }

// IDMapping is one user-namespace id range: ContainerID..+Size maps to
// HostID..+Size.
type IDMapping struct {
	ContainerID uint32
	HostID      uint32
	Size        uint32
}

// RootFS describes the sandbox's root filesystem.
type RootFS struct {
	// Dir is an unpacked image rootfs. Backends that support it lay a
	// per-sandbox writable layer over it, so the directory is never changed.
	// Empty = the backend's default root (e.g. read-only host system dirs).
	Dir string
	// ReadOnly mounts the root read-only.
	ReadOnly bool
}

// Spec describes one sandbox. Backends reject fields they cannot honour
// (see Features), naming the field.
type Spec struct {
	Owner   string // owning client; every operation checks it
	Name    string // unique per owner; becomes part of the backend's id
	RootFS  RootFS
	Init    []string // init process argv; empty = the backend's idle wait (exec mode)
	Env     []string // environment of the init process
	Mounts  []Mount
	Network Network // "" = NetworkNone
	Limits  Limits
	UIDMap  []IDMapping // user-namespace uid ranges; empty = backend default
	GIDMap  []IDMapping // user-namespace gid ranges
	Labels  map[string]string
}

// Validate checks the backend-independent rules of a spec.
func (s Spec) Validate() error {
	var errs []string
	if strings.TrimSpace(s.Owner) == "" {
		errs = append(errs, "owner is required")
	}
	if !validName(s.Name) {
		errs = append(errs, fmt.Sprintf("name %q must be 1-64 chars of [A-Za-z0-9_.-]", s.Name))
	}
	if s.Network != "" && s.Network != NetworkNone && s.Network != NetworkHost {
		errs = append(errs, fmt.Sprintf("network %q must be %q or %q", s.Network, NetworkNone, NetworkHost))
	}
	for _, m := range s.Mounts {
		if !cleanAbs(m.Source) || !cleanAbs(m.Target) || m.Target == "/" {
			errs = append(errs, fmt.Sprintf("mount %q -> %q needs absolute, clean paths and a target other than /", m.Source, m.Target))
		}
	}
	if s.RootFS.Dir != "" && !cleanAbs(s.RootFS.Dir) {
		errs = append(errs, fmt.Sprintf("rootfs %q must be an absolute, clean path", s.RootFS.Dir))
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalidSpec, strings.Join(errs, "; "))
	}
	return nil
}

// EffectiveNetwork returns the network mode with the default applied.
func (s Spec) EffectiveNetwork() Network {
	if s.Network == "" {
		return NetworkNone
	}
	return s.Network
}

func cleanAbs(p string) bool { return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p }

func validName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for _, r := range n {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.'
		if !ok {
			return false
		}
	}
	return true
}

// ProcessSpec is one process to run in a sandbox (exec mode).
type ProcessSpec struct {
	Args   []string // Args[0] is the command
	Env    []string // complete environment; nothing is inherited
	Stdin  io.Reader
	Stdout io.Writer // nil = discard
	Stderr io.Writer // nil = discard; backends without separate stderr reject a non-nil value
	// Files are written into the sandbox before the process starts
	// (path inside the sandbox → content). Backend feature FeatureExecFiles.
	Files map[string]string
}

// ExitStatus is how a process ended.
type ExitStatus struct {
	Code int // exit code; -1 when the process did not exit normally
}
