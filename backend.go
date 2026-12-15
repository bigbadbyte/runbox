package sandbox

import (
	"context"
	"os"
	"time"
)

// Backend is one isolation kind (runc, jail, sysbox, …): it creates
// sandboxes and finds them again after the caller restarts. Implementations
// live in sub-packages; a caller compiles only those it imports and
// registers them in a Registry.
//
// Inventory is required (RFC 057 Q5): every backend's sandboxes can outlive
// the process that made them, so every backend must be able to list and
// clean them up.
type Backend interface {
	Creator
	Inventory
}

// Creator describes a backend and creates its sandboxes.
type Creator interface {
	Name() string
	// Properties are the isolation guarantees the backend provides.
	Properties() PropertySet
	// Features are the Spec/ProcessSpec fields the backend honours.
	Features() FeatureSet
	// Preflight returns nil when the backend can run here, or why not
	// (missing binary, not root, runtime not registered, no /dev/kvm…).
	Preflight(ctx context.Context) error
	// Create starts a sandbox. The spec is checked first (CheckSpec).
	Create(ctx context.Context, s Spec) (Sandbox, error)
}

// AdoptPreflighter is an optional Creator ability: a cheaper Preflight
// that only says whether the backend's leftovers can be listed, adopted
// and removed here, without preparing to create (no image pull or
// unpack). Callers that only adopt use it; backends without it get
// Preflight.
type AdoptPreflighter interface {
	AdoptPreflight(ctx context.Context) error
}

// AdoptPreflight runs b's AdoptPreflight when it has one, else Preflight.
func AdoptPreflight(ctx context.Context, b Creator) error {
	if a, ok := b.(AdoptPreflighter); ok {
		return a.AdoptPreflight(ctx)
	}
	return b.Preflight(ctx)
}

// Sandbox is one running isolated environment.
type Sandbox interface {
	ID() string
	// Exec starts a process inside the sandbox (exec mode).
	Exec(ctx context.Context, p ProcessSpec) (Process, error)
	// Wait blocks until the sandbox's init process exits (agent mode) or
	// the sandbox is stopped/removed.
	Wait(ctx context.Context) (ExitStatus, error)
	// Stop asks the init process to end, killing it after grace.
	Stop(ctx context.Context, grace time.Duration) error
	// Remove stops the sandbox and releases everything it holds. Safe to
	// call more than once.
	Remove(ctx context.Context) error
}

// FileReader is an optional Sandbox ability: read one small file from
// inside the sandbox without starting a process (an agent-mode sandbox's
// image reports its progress this way, e.g. gha-scaleset's /run/gha-phases).
// Reads are capped at MaxReadFile bytes. Sandboxes without it can't.
type FileReader interface {
	ReadFile(ctx context.Context, path string) ([]byte, error)
}

// MaxReadFile caps FileReader reads (1 MiB, as gha-scaleset's).
const MaxReadFile = 1 << 20

// Pider is an optional Sandbox ability: the host pid of a running
// sandbox's init process (a frontend's privileged helper joins its
// namespaces, e.g. for ID-mapped mounts). Sandboxes without it can't.
type Pider interface {
	InitPid(ctx context.Context) (int, error)
}

// Process is one process started by Sandbox.Exec.
type Process interface {
	// Wait blocks until the process exits and its output is flushed.
	Wait(ctx context.Context) (ExitStatus, error)
	Signal(sig os.Signal) error
}

// Info describes a sandbox found by Inventory.List.
type Info struct {
	ID     string
	Owner  string
	Name   string
	Labels map[string]string
	// Running: the sandbox is still in use (init alive; jail: the process
	// that created it is alive). A stopped sandbox is left over and can be
	// adopted and removed.
	Running bool
	// Held: another live process holds the sandbox (it created or adopted
	// it). Restarted callers leave held, running sandboxes alone. Drivers
	// that can't tell report true.
	Held bool
}

// Inventory finds sandboxes that survived a restart of the caller and takes
// them over.
type Inventory interface {
	// List returns the sandboxes of owner. Other owners' sandboxes are never
	// returned.
	List(ctx context.Context, owner string) ([]Info, error)
	// Adopt returns a handle to an existing sandbox; ErrForeign if it
	// belongs to another owner, ErrNotFound if it does not exist.
	Adopt(ctx context.Context, id, owner string) (Sandbox, error)
}
