// Package sysbox is the Sysbox backend: an engine container under the
// sysbox-runc runtime (RFC 056). Sysbox gives every container a user
// namespace and its own seccomp profile, and an inner dockerd runs without
// privilege. Sysbox CE maps all containers to one common uid range, so there
// is no tenant_uid_isolation; it refuses the host network namespace
// (checked live 2026-11-25), and bwrap-style nested namespaces fail
// (nestybox/sysbox#1058).
package sysbox

import (
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Name is the backend name; Runtime the engine runtime it uses.
const (
	Name    = "sysbox"
	Runtime = "sysbox-runc"
)

// Properties are Sysbox CE's guarantees.
var Properties = sandbox.NewSet(sandbox.PropUserNS, sandbox.PropSyscallFilter, sandbox.PropNestedDocker)

// New returns the backend over the deployment's engine options.
func New(o engine.Options) (*engine.Backend, error) {
	return engine.New(engine.Config{Name: Name, Runtime: Runtime, Properties: Properties, Options: o})
}
