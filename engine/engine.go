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
	"net/netip"
	"time"

	"github.com/bigbadbyte/runbox"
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

// FileReader is an optional Engine ability: copy one small file (at most
// sandbox.MaxReadFile bytes) out of a container, running or not.
type FileReader interface {
	ReadFile(ctx context.Context, id, path string) ([]byte, error)
}

// Pider is an optional Engine ability: the host pid of a running
// container's init (an error if it is not running).
type Pider interface {
	Pid(ctx context.Context, id string) (int, error)
}

// Keeper is an optional Engine ability behind sandbox.FeatureKeep: the
// primitives to keep a container's state. The driver (Backend) decides what
// to keep and when; refs and names come from it.
type Keeper interface {
	// ImageInfo returns the id and labels of a local image; ErrNotFound if
	// it is not there.
	ImageInfo(ctx context.Context, ref string) (id string, labels map[string]string, err error)
	// Commit saves container id's root filesystem as image ref with labels
	// (the container is paused meanwhile). Labels the container had and
	// labels doesn't name must not reach the image (or only with an empty
	// value, where the engine can't drop them).
	Commit(ctx context.Context, id, ref string, labels map[string]string) error
	// RemoveImage removes image ref; ErrNotFound if it is not there.
	RemoveImage(ctx context.Context, ref string) error
	// RemoveVolume removes the named volume; ErrNotFound if it is not there.
	RemoveVolume(ctx context.Context, name string) error
}

// ImageConfig is what a host backend needs of an image to run it without
// a container (hostrun).
type ImageConfig struct {
	ID         string // content address ("sha256:...")
	Env        []string
	Entrypoint []string
	Cmd        []string
	Labels     map[string]string
}

// ImageExporter is an optional Engine ability: an image's config and its
// flattened root filesystem (tar).
type ImageExporter interface {
	ImageConfig(ctx context.Context, ref string) (ImageConfig, error)
	ExportImage(ctx context.Context, ref string, w io.Writer) error
}

// Networker is an optional Engine ability: a container's IPv4 address on
// an engine network, and that network's gateway and prefix length.
type Networker interface {
	ContainerIP(ctx context.Context, id, network string) (netip.Addr, error)
	NetworkConfig(ctx context.Context, network string) (gateway netip.Addr, prefixLen int, err error)
}

// Daemon answers preflight questions.
type Daemon interface {
	// Runtimes are the OCI runtime names the engine has registered.
	Runtimes(ctx context.Context) ([]string, error)
	// EnsureImage makes ref present, pulling it if missing.
	EnsureImage(ctx context.Context, ref string) error
}

// ImageAuth are registry credentials for one pull; zero = anonymous.
type ImageAuth struct{ Username, Password string }

// AuthPuller is an optional Engine ability: EnsureImage with registry
// credentials. They go to the image's registry only, and errors never
// contain the password.
type AuthPuller interface {
	EnsureImageAuth(ctx context.Context, ref string, auth ImageAuth) error
}

// Container is what Run creates.
type Container struct {
	Name     string // engine container name, unique on the daemon
	Image    string
	Runtime  string   // OCI runtime registered in the engine (sysbox-runc, runsc, kata)
	Init     []string // entrypoint argv; nil = the image's own entrypoint and command
	TinyInit bool     // run Init under the engine's init (signal forwarding, reaping)
	Env      []string
	Hostname string
	Labels   map[string]string
	Mounts   []sandbox.Mount // bind mounts
	Network  sandbox.Network // none, host or an engine network name
	DNS      []string        // resolver addresses; empty = the engine's default
	// Share is the engine name of a container whose network namespace this
	// one joins (Network, DNS and Hostname are ignored then).
	Share    string
	Hosts    []sandbox.HostEntry // extra /etc/hosts entries
	Limits   sandbox.Limits      // memory limit includes swap: no swap beyond it
	FS       sandbox.FS          // tmpfs /tmp, shm size, read-only paths
	ReadOnly bool                // read-only root filesystem
	Volumes  []NamedVolume       // engine named volumes (created when missing, kept on Remove)
	// PrivilegeGain: setuid binaries work inside (Options.PrivilegeGain);
	// false = no-new-privileges.
	PrivilegeGain bool
	Security      Security // Config.Security
}

// NamedVolume is an engine named volume mounted at Target.
type NamedVolume struct{ Name, Target string }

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
