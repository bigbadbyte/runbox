package testutil

import "github.com/bigbadbyte/runbox/adapters/ci/runtime"

// GHARuntimes are gha-scaleset's runtimes with their full capabilities
// (rfc GHA-022), so config tests run its documents unchanged. The adapter's
// own registration (adapters/gha/app) declares only what it has ported.
var GHARuntimes = []struct {
	Name string
	Caps runtime.Capabilities
}{
	{"sysbox-runc", runtime.Capabilities{
		Isolation: runtime.IsolationContainerUserns, HostKernel: true, NestedDocker: true,
		LiveVolumes: true, StartVolumes: true, NoexecVolumes: true,
		DiskCap: true, ClonedVolumes: true, Floors: true, IOLimits: true, Stats: true, Sticky: true,
	}},
	{"runc", runtime.Capabilities{
		Isolation: runtime.IsolationContainer, HostKernel: true, NestedDocker: true, NestedNamespaces: true,
		StartVolumes: true, NoexecVolumes: true,
		DiskCap: true, ClonedVolumes: true, Floors: true, IOLimits: true, Stats: true, Sticky: true,
	}},
	{"host", runtime.Capabilities{
		Isolation: runtime.IsolationProcess, HostKernel: true, NestedDocker: true, NestedNamespaces: true,
		StartVolumes: true, NoexecVolumes: true, Floors: true, Stats: true, DaemonRoot: true, Sticky: true,
	}},
}

// RegisterGHARuntimes registers GHARuntimes, skipping names already registered.
func RegisterGHARuntimes() {
	for _, r := range GHARuntimes {
		if _, ok := runtime.CapabilitiesOf(r.Name); !ok {
			runtime.Register(r.Name, r.Caps)
		}
	}
}
