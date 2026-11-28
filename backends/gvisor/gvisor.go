// Package gvisor is the gVisor backend: an engine container under the runsc
// runtime (RFC 056). Workload syscalls are served by gVisor's user-space
// kernel, so the host kernel is shielded; there is no host network.
// Settled live 2026-11-28 (runsc release-20261123.0, RFC 056): the host-side
// sentry and gofer run as host root with an identity uid map (reduced
// capabilities, their own seccomp filter), so userns is not claimed; one
// uid mapping for every sandbox, so no tenant_uid_isolation; inside,
// unshare -U works but mount/pid namespaces fail, so no nested_namespaces;
// no nested docker.
package gvisor

import (
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Name is the backend name; Runtime the engine runtime it uses.
const (
	Name    = "gvisor"
	Runtime = "runsc"
)

// Properties are gVisor's verified guarantees.
var Properties = sandbox.NewSet(sandbox.PropSyscallFilter, sandbox.PropHostKernelShielded)

// New returns the backend over the deployment's engine options.
func New(o engine.Options) (*engine.Backend, error) {
	return engine.New(engine.Config{Name: Name, Runtime: Runtime, Properties: Properties, Options: o})
}
