// Package engine is the container-engine port (RFC 057 Phase 3, RFC 056
// "Drivers") and the one driver every engine backend shares. A backend
// (sysbox, gvisor, kata; packages under backends/) only names the engine's
// OCI runtime, its properties and extra preflight checks; the engine adapter
// (engine/docker, its own module) talks to the daemon.
//
// The port has no field for privileged mode, host namespaces other than the
// network, capabilities or the engine's socket: a sandbox can never get
// them, whatever the adapter.
package engine

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// ErrNotFound is what adapters wrap when a container does not exist.
var ErrNotFound = errors.New("container not found")

// Engine is a container engine (Docker Engine API, later containerd).
type Engine interface {
	Containers
	Execer
	Daemon
}

// Containers manages containers. Adapters apply no ownership policy; the
// driver checks the owner labels before every change.
type Containers interface {
	// Run creates and starts a container; it is removed again if the start
	// fails. Returns the engine's container id.
	Run(ctx context.Context, c Container) (string, error)
	// Inspect returns one container; ErrNotFound if it does not exist.
	Inspect(ctx context.Context, id string) (State, error)
	// List returns the containers (running or not) carrying every label in
	// match.
	List(ctx context.Context, match map[string]string) ([]State, error)
	// Stop signals the init process, kills it after grace.
	Stop(ctx context.Context, id string, grace time.Duration) error
	// Remove force-removes a container and its anonymous volumes.
	Remove(ctx context.Context, id string) error
	// Wait blocks until the container is not running; its exit code.
	Wait(ctx context.Context, id string) (int, error)
}

// Execer runs processes in running containers.
type Execer interface {
	Exec(ctx context.Context, id string, p ExecSpec) (sandbox.Process, error)
}

// Daemon answers preflight questions.
type Daemon interface {
	// Runtimes are the OCI runtime names the engine has registered.
	Runtimes(ctx context.Context) ([]string, error)
	// EnsureImage makes ref present, pulling it if missing.
	EnsureImage(ctx context.Context, ref string) error
}

// Container is what Run creates.
type Container struct {
	Name     string // engine container name, unique on the daemon
	Image    string
	Runtime  string   // OCI runtime registered in the engine (sysbox-runc, runsc, kata)
	Init     []string // entrypoint argv
	TinyInit bool     // run Init under the engine's init (signal forwarding, reaping)
	Env      []string
	Hostname string
	Labels   map[string]string
	Mounts   []sandbox.Mount // bind mounts
	Network  sandbox.Network
	Limits   sandbox.Limits // memory limit includes swap: no swap beyond it
	ReadOnly bool           // read-only root filesystem
}

// State is a container as the engine reports it.
type State struct {
	ID      string
	Name    string // without the leading "/" the Docker API adds
	Labels  map[string]string
	Running bool
}

// ExecSpec is one process to run in a container.
type ExecSpec struct {
	Args   []string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer // never nil (the driver passes io.Discard)
	Stderr io.Writer // never nil; separate from Stdout
}
