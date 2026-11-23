package sandbox

import (
	"context"
	"os"
	"time"
)

// Backend creates sandboxes of one isolation kind (runc, jail, sysbox, …).
// Implementations live in sub-packages; a caller compiles only those it
// imports and registers them in a Registry.
type Backend interface {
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

// Process is one process started by Sandbox.Exec.
type Process interface {
	// Wait blocks until the process exits and its output is flushed.
	Wait(ctx context.Context) (ExitStatus, error)
	Signal(sig os.Signal) error
}

// Info describes a sandbox found by Inventory.List.
type Info struct {
	ID      string
	Owner   string
	Name    string
	Labels  map[string]string
	Running bool
}

// Inventory is an optional backend ability: find sandboxes that survived a
// restart of the caller, and take them over. Callers type-assert for it.
type Inventory interface {
	// List returns the sandboxes of owner. Other owners' sandboxes are never
	// returned.
	List(ctx context.Context, owner string) ([]Info, error)
	// Adopt returns a handle to an existing sandbox; ErrForeign if it
	// belongs to another owner, ErrNotFound if it does not exist.
	Adopt(ctx context.Context, id, owner string) (Sandbox, error)
}
