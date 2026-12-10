package app

import (
	"context"
	"net/netip"
	"path/filepath"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/runtime"
	"github.com/bigbadbyte/runbox/hostrun"
	"github.com/bigbadbyte/runbox/uidslots"
)

// HostUnitPrefix names host runners' systemd units (gha-scaleset's; a named
// install sets its own, RFC 002).
var HostUnitPrefix = "gha-host-runner-"

// HostUsernsBlock is gha-scaleset's reserved id block of host runners in a
// user namespace (runner.sandbox.host.userns; /etc/subuid and /etc/subgid
// line gha-host-runners:1879048192:4194304).
var HostUsernsBlock = uidslots.Block{Owner: "gha-host-runners", Base: 0x70000000, Size: 65536, Slots: 64}

// HostSlotsDir is where the root side claims the user namespace slots.
func HostSlotsDir(dir string) string { return filepath.Join(hostDir(dir), "userns") }

func hostDir(dir string) string {
	if dir == "" {
		return hostrun.DefaultDir
	}
	return dir
}

// HostOptions are runtime host's: its root side (hostrun.Local in a root
// process, the root helper's client in a dropped one) and
// runner.sandbox.host.*.
type HostOptions struct {
	Root    hostrun.Root
	Dir     string // runner.sandbox.host.dir
	RunMB   int64  // runner.sandbox.host.runMB
	Userns  bool   // runner.sandbox.host.userns
	HostDNS func() []netip.Addr
	Checks  []func(context.Context) error // preflight (the subuid block)
}

// HostOptionsOf is c's runner.sandbox.host.* (Root, HostDNS and Checks
// are the caller's).
func HostOptionsOf(c *config.Config) HostOptions {
	h := c.Run.Sandbox.Host
	return HostOptions{Dir: hostDir(h.Dir), RunMB: h.RunMB, Userns: h.Userns}
}

// newHost builds a hostrun backend; its holders share the engine's prefix
// and state dir.
func newHost(o BackendOptions) (Backend, error) {
	e, h := o.Engine, o.Host
	return hostrun.New(hostrun.Config{Engine: e.Engine, Root: h.Root, Dir: h.Dir, Checks: h.Checks, Image: e.Image,
		ImageAuth: e.ImageAuth, Prefix: e.Prefix, UnitPrefix: HostUnitPrefix, StateDir: hostStateDir(e.StateDir),
		RunMB: h.RunMB, Userns: h.Userns, HostDNS: h.HostDNS})
}

// hostStateDir keeps hostrun's claim files apart from the engine's.
func hostStateDir(engineState string) string {
	if engineState == "" {
		return ""
	}
	return filepath.Join(engineState, hostrun.Name)
}

// hostRuntime is gha-scaleset's runtime host (rfc GHA-017/026): a runner
// is a systemd service in its own namespaces on the host kernel, its
// network a holder container's. No per-job volumes, disk cap, IO limits
// or cloned volumes (gha-scaleset's host has none).
var hostRuntime = Runtime{Name: "host", Backend: hostrun.Name, New: newHost, Env: []string{EnvConfined + "=1"},
	Caps: runtime.Capabilities{
		Isolation: runtime.IsolationProcess, HostKernel: true, NestedDocker: true, NestedNamespaces: true,
		StartVolumes: true, NoexecVolumes: true, Floors: true, DaemonRoot: true, Sticky: true,
	},
	// runner.sandbox.host.userns: root inside is not root outside, so
	// confinement (metric, warning) is userns, as gha-scaleset's SetUserns.
	Tune: func(c *config.Config, caps *runtime.Capabilities) {
		if c.Run.Sandbox.Host.Userns {
			caps.Isolation = runtime.IsolationContainerUserns
		}
	},
}
