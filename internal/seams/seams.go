// Package seams holds the test-only fault-injection points of the module's
// drivers. It is internal, so code outside this module cannot reach it:
// production users of the module can never set a fault. A caller's tests
// reach it only through sandboxtest.BridgeSeams, which refuses to run
// outside a test binary.
//
// Only tests assign these, and faults only in the destructive teardown
// tests, which run solely inside disposable containers.
package seams

// FaultFunc is called just before a driver unmounts its recorded mounts. It
// returns the mount list the driver will then unmount (returning nil
// simulates unmounts that were silently skipped). stage names the point
// ("before_unmount" for the jail, "oci_before_unmount" for runc).
type FaultFunc func(stage, dir string, mounts []string) []string

var (
	// MountInfoPath is the mount table the safe teardown reads. Tests point
	// it at fixtures (or at an empty file, to simulate a lying mount table).
	MountInfoPath = "/proc/self/mountinfo"
	// TeardownFault is the module's own fault; nil = none.
	TeardownFault FaultFunc

	// Bridged sources (set by sandboxtest.BridgeSeams): read on every use,
	// so the caller's test variables stay authoritative.
	mountInfoSource func() string
	faultSource     func() FaultFunc
)

// Bridge installs the caller-side sources. nil arguments remove them.
func Bridge(mountInfo func() string, fault func() FaultFunc) {
	mountInfoSource, faultSource = mountInfo, fault
}

// MountInfo returns the mount table path in effect: a non-empty bridged
// path, else MountInfoPath.
func MountInfo() string {
	if mountInfoSource != nil {
		if p := mountInfoSource(); p != "" {
			return p
		}
	}
	return MountInfoPath
}

// Fault returns the fault in effect: TeardownFault, else a bridged one, else
// nil.
func Fault() FaultFunc {
	if TeardownFault != nil {
		return TeardownFault
	}
	if faultSource != nil {
		return faultSource()
	}
	return nil
}
