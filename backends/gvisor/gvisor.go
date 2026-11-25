// Package gvisor is the gVisor backend: an engine container under the runsc
// runtime (RFC 056). Workload syscalls are served by gVisor's user-space
// kernel, so the host kernel is shielded; there is no host network. The
// properties RFC 056 marks unverified (tenant uid isolation, nested docker,
// nested namespaces) are left out until a live test settles them.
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
var Properties = sandbox.NewSet(sandbox.PropUserNS, sandbox.PropSyscallFilter, sandbox.PropHostKernelShielded)

// New returns the backend over the deployment's engine options.
func New(o engine.Options) (*engine.Backend, error) {
	return engine.New(engine.Config{Name: Name, Runtime: Runtime, Properties: Properties, Options: o})
}
