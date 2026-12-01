package confined_test

import (
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/backends/confined"
	"github.com/bigbadbyte/runbox/sandboxtest"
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
