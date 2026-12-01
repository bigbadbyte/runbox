package rundisk

import "github.com/bigbadbyte/runbox/adapters/gha/runtime"

// The runtime the configs in these tests name, with the disk cap.
func init() {
	runtime.Register("sysbox-runc", runtime.Capabilities{
		Isolation: runtime.IsolationContainerUserns, HostKernel: true, NestedDocker: true, DiskCap: true,
	})
}
