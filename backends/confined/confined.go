// Package confined is the confined-runc backend: an engine container under
// plain runc, relaxed so a nested dockerd and nested namespaces (bwrap)
// work without a user namespace (gha-scaleset's runtime "runc", its rfc
// GHA-017). Every capability but SYS_MODULE, SYS_RAWIO and SYS_BOOT;
// seccomp, AppArmor and the /proc, /sys masks lifted; the engine's default
// device cgroup kept, so no host block device is reachable. /var/lib/docker
// gets its own anonymous volume (nested overlay2 can't run on the
// container's overlay root). It protects the host from accidents, not from
// a job escaping on purpose: root inside is root on the host. No
// properties beyond nested docker and nested namespaces.
package confined

import (
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Name is the backend name; Runtime the engine runtime it uses.
const (
	Name    = "confined"
	Runtime = "runc"
)

// Properties are what it guarantees: nothing about isolation.
var Properties = sandbox.NewSet(sandbox.PropNestedDocker, sandbox.PropNestedNamespaces)

// Security is the relaxation (gha-scaleset's Confined variant).
var Security = engine.Security{
	CapAdd:     []string{"ALL"},
	CapDrop:    []string{"SYS_MODULE", "SYS_RAWIO", "SYS_BOOT"},
	Unconfined: true,
	Scratch:    []string{"/var/lib/docker"},
}

// New returns the backend over the deployment's engine options.
func New(o engine.Options) (*engine.Backend, error) {
	return engine.New(engine.Config{Name: Name, Runtime: Runtime, Properties: Properties, Security: Security, Options: o})
}
