// Package hub is the sandbox host as a library (RFC 057 Layer 2, GHA-023
// §2 API v1 in process): profiles, SandboxJob v1, resolution against
// override bounds, admission, quotas, lifetimes, adoption after a restart,
// and events. Frontends (wisp's command server, CI adapters) are clients;
// each has an owner it cannot choose.
package hub

import (
	"context"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// Handle names one sandbox of a client: "<profile>.<name>". Handles are
// scoped to their client; another client's handle is never found.
type Handle string

// Lifecycle creates, updates, lists and deletes sandboxes (GHA-023 §2
// POST/PUT/GET/DELETE /v1/sandboxes).
type Lifecycle interface {
	// Create resolves j against its profile, admits it and starts the
	// sandbox. Errors: *InvalidJobError (422), *Refusal (429),
	// ErrProfileDenied, ErrExists, sandbox.ErrIsolationUnavailable.
	Create(ctx context.Context, client string, j Job) (Handle, Resolved, error)
	// UpdateLive applies the job and live parts of j to a running sandbox
	// (PUT .../job). Any start-time field set in j is rejected (422).
	UpdateLive(ctx context.Context, client string, h Handle, j Job) error
	// Delete stops and removes the sandbox and frees its booking.
	Delete(ctx context.Context, client string, h Handle) error
	// List returns the client's sandboxes.
	List(ctx context.Context, client string) ([]SandboxInfo, error)
}

// Executor runs processes in exec-mode sandboxes. Every exec resets the
// sandbox's idle clock; callers must Wait on the returned Process.
type Executor interface {
	Exec(ctx context.Context, client string, h Handle, p sandbox.ProcessSpec) (sandbox.Process, error)
}

// Reader reads small files from a sandbox in either mode (an agent's
// image reports its progress in a file, e.g. gha-scaleset's
// /run/gha-phases). A read does not count as use: the idle clock is left
// alone. Errors: sandbox.ErrNotFound, sandbox.ErrUnsupported (the backend
// can't read files).
type Reader interface {
	ReadFile(ctx context.Context, client string, h Handle, path string) ([]byte, error)
}

// Pider reports the host pid of a running sandbox's init (a frontend's
// privileged helper joins its namespaces, e.g. gha-scaleset's ID-mapped
// per-job volumes). Not part of Service: only local frontends can use a
// host pid. Errors: sandbox.ErrNotFound, sandbox.ErrUnsupported.
type Pider interface {
	InitPid(ctx context.Context, client string, h Handle) (int, error)
}

// Observer shows profiles and sandbox events.
type Observer interface {
	// Profiles lists the profiles the client may use, with quota, use and
	// whether a backend is available now.
	Profiles(ctx context.Context, client string) ([]ProfileInfo, error)
	// Events streams the client's sandbox events until ctx ends or the hub
	// closes. Slow readers miss events (the channel never blocks the hub).
	Events(ctx context.Context, client string) (<-chan Event, error)
}

// Service is everything a frontend asks of the sandbox host.
type Service interface {
	Lifecycle
	Executor
	Reader
	Observer
}

// State is where a sandbox is in its life.
type State string

const (
	StateCreating State = "creating"
	StateRunning  State = "running"
	// StateRemoving: being removed, or a removal failed and is retried
	// (the sandbox still counts against quotas and admission).
	StateRemoving State = "removing"
)

// SandboxInfo describes one of a client's sandboxes.
type SandboxInfo struct {
	Handle   Handle
	ID       string // the backend's id
	State    State
	Created  time.Time // creation or adoption
	LastUsed time.Time
	Resolved Resolved
}

// ProfileInfo describes a profile as one client sees it (GET /v1/profiles).
type ProfileInfo struct {
	Name         string
	Mode         string
	Require      sandbox.PropertySet
	Backends     []string
	Overridable  []string // override keys
	MaxSandboxes int      // the profile's cap; 0 = none
	Used         int      // the profile's sandboxes, all clients
	ClientMax    int      // the client's cap; 0 = none
	ClientUsed   int      // the client's sandboxes, all profiles
	// Available is false when no allowed backend qualifies now; Reason says why.
	Available bool
	Reason    string
}

// EventKind says what happened.
type EventKind string

const (
	// EventExited: an agent-mode sandbox's init exited; the hub removed it.
	EventExited EventKind = "exited"
	// EventEvicted: removed to make room (EvictLRU).
	EventEvicted EventKind = "evicted"
	// EventIdleExpired: removed after lifetime.idle without use.
	EventIdleExpired EventKind = "idle-expired"
	// EventMaxExpired: removed after lifetime.max.
	EventMaxExpired EventKind = "max-expired"
	// EventRemoveFailed: a removal failed; the hub keeps the sandbox (state
	// removing) and retries. The removal's own event follows its success.
	EventRemoveFailed EventKind = "remove-failed"
)

// Event is one thing that happened to a client's sandbox.
type Event struct {
	Kind   EventKind
	Handle Handle
	At     time.Time
	Detail string
}
