// Package testenv holds the guards that keep the module's root-only tests
// (real mounts, jails, runc) off real hosts. They run only as root inside a
// disposable container marked WISP_DISPOSABLE_TEST_ENV=1, which only
// scripts/test-in-container.sh sets.
//
// History (wisp): run as root on a real host, jail tests destroyed host data
// twice (2026-10-29: /usr/bin; 2026-10-30: / via a mutation test).
package testenv

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// DisposableEnv is the variable the container test runner sets.
const DisposableEnv = "WISP_DISPOSABLE_TEST_ENV"

// Paths read by InContainer; variables so tests can point them at fixtures.
var (
	dockerEnvPath = "/.dockerenv"
	cgroupPath    = "/proc/1/cgroup"
	geteuid       = os.Geteuid
)

// InContainer reports whether the process runs inside a docker/containerd
// container.
func InContainer() bool {
	if _, err := os.Stat(dockerEnvPath); err == nil {
		return true
	}
	b, _ := os.ReadFile(cgroupPath)
	return strings.Contains(string(b), "docker") || strings.Contains(string(b), "containerd")
}

// Disposable reports whether this is a marked, disposable test container.
func Disposable() bool { return os.Getenv(DisposableEnv) == "1" && InContainer() }

// RequireDisposableRoot skips t unless running as root in a disposable
// container.
func RequireDisposableRoot(t testing.TB) {
	t.Helper()
	if geteuid() != 0 {
		t.Skip("needs root (run via scripts/test-in-container.sh)")
	}
	if !Disposable() {
		t.Skip("mount tests only run in a disposable container (scripts/test-in-container.sh)")
	}
}

// Gate is for TestMain: it returns an error when the tests run as root
// outside a disposable container, so the package refuses to run at all.
func Gate(pkg string) error {
	if geteuid() == 0 && !Disposable() {
		return fmt.Errorf("%s tests REFUSED: root outside a disposable test container", pkg)
	}
	return nil
}
