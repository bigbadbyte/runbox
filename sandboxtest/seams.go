package sandboxtest

import (
	"errors"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/seams"
)

// testing.Testing, a variable so the refusal can be tested.
var inTestBinary = testing.Testing

// BridgeSeams connects a caller's own test seams to the module's drivers,
// for callers whose teardown tests predate the module (wisp's destructive
// teardown tests). Both functions are read on every use, so the caller's
// variables stay authoritative:
//
//   - mountInfo returns the mount table path safefs reads ("" = the real
//     /proc/self/mountinfo);
//   - fault returns the teardown fault drivers call before unmounting (nil
//     = none). It gets the stage ("before_unmount", "oci_before_unmount"),
//     the sandbox directory and the recorded mounts, and returns the mounts
//     the driver will then unmount.
//
// It refuses to run outside a test binary, so production code can never
// install a fault. Passing nil for both removes the bridge.
func BridgeSeams(mountInfo func() string, fault func() func(stage, dir string, mounts []string) []string) error {
	if !inTestBinary() {
		return errors.New("sandboxtest: BridgeSeams is for tests only")
	}
	var f func() seams.FaultFunc
	if fault != nil {
		f = func() seams.FaultFunc { return fault() }
	}
	seams.Bridge(mountInfo, f)
	return nil
}
