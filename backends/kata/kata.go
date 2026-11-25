// Package kata is the Kata Containers backend: an engine container under
// the kata runtime, i.e. a lightweight VM per sandbox (RFC 056). The guest
// kernel is the boundary; each sandbox is its own VM, so tenants never
// share a uid range. Needs KVM; no host network.
package kata

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Name is the backend name; Runtime the engine runtime it uses.
const (
	Name    = "kata"
	Runtime = "kata"
)

// Properties are Kata's guarantees.
var Properties = sandbox.NewSet(
	sandbox.PropUserNS, sandbox.PropTenantUIDIsolation, sandbox.PropSyscallFilter, sandbox.PropHostKernelShielded,
	sandbox.PropHardwareBoundary, sandbox.PropNestedDocker, sandbox.PropNestedNamespaces,
)

// kvmDevice is /dev/kvm; a variable for tests.
var kvmDevice = "/dev/kvm"

// New returns the backend over the deployment's engine options.
func New(o engine.Options) (*engine.Backend, error) {
	return engine.New(engine.Config{Name: Name, Runtime: Runtime, Properties: Properties, Options: o,
		Checks: []func(context.Context) error{checkKVM}})
}

// checkKVM: the host can run VMs.
func checkKVM(context.Context) error {
	fi, err := os.Stat(kvmDevice)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s missing: the host has no KVM (nested virtualization off?)", kvmDevice)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", kvmDevice, err)
	}
	if fi.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("%s is not a character device", kvmDevice)
	}
	return nil
}
