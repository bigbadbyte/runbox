package config

import "github.com/bigbadbyte/runbox/adapters/gha/runtime"

// gha-scaleset's runtimes with their full capabilities, so its config tests
// run unchanged (rfc GHA-022). The adapter's own registration (app) declares
// only what it has ported.
func init() {
	runtime.Register("sysbox-runc", runtime.Capabilities{
		Isolation: runtime.IsolationContainerUserns, HostKernel: true, NestedDocker: true,
		LiveVolumes: true, StartVolumes: true, NoexecVolumes: true,
		DiskCap: true, ClonedVolumes: true, Floors: true, IOLimits: true, Stats: true, Sticky: true,
	})
	runtime.Register("runc", runtime.Capabilities{
		Isolation: runtime.IsolationContainer, HostKernel: true, NestedDocker: true, NestedNamespaces: true,
		StartVolumes: true, NoexecVolumes: true,
		DiskCap: true, ClonedVolumes: true, Floors: true, IOLimits: true, Stats: true, Sticky: true,
	})
	runtime.Register("host", runtime.Capabilities{
		Isolation: runtime.IsolationProcess, HostKernel: true, NestedDocker: true, NestedNamespaces: true,
		StartVolumes: true, NoexecVolumes: true, Floors: true, Stats: true, DaemonRoot: true, Sticky: true,
	})
}
