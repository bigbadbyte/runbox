package confined_test

import (
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/backends/confined"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func TestContract(t *testing.T) { sandboxtest.Contract(t, sandboxtest.EngineHarness(confined.New)) }

// It claims no isolation property: root inside is root on the host.
func TestNoIsolationClaimed(t *testing.T) {
	for _, p := range []sandbox.Property{sandbox.PropUserNS, sandbox.PropSyscallFilter, sandbox.PropTenantUIDIsolation} {
		if confined.Properties.Has(p) {
			t.Fatalf("claims %s", p)
		}
	}
}
