package sysbox_test

import (
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/backends/sysbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func TestContract(t *testing.T) { sandboxtest.Contract(t, sandboxtest.EngineHarness(sysbox.New)) }

func TestNoHostNetwork(t *testing.T) {
	// sysbox refuses to share the host network namespace (user namespace).
	if sysbox.Properties.Has("host_network") || sysbox.Properties.Has("tenant_uid_isolation") {
		t.Fatalf("properties: %s", sysbox.Properties)
	}
}
