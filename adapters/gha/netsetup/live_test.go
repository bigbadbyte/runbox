package netsetup

import (
	"os"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
)

// TestLiveIPTables installs the firewall with the real iptables, then checks
// it, reinstalls it (idempotent) and checks again. Only inside a throwaway
// container with its own network namespace (scripts/test-gha-adapter-live.sh
// firewall): it creates DOCKER-USER itself and must never run on a host.
func TestLiveIPTables(t *testing.T) {
	if os.Getenv("SANDBOX_GHA_FW_LIVE") != "1" {
		t.Skip("set SANDBOX_GHA_FW_LIVE=1 inside a throwaway container (scripts/test-gha-adapter-live.sh firewall)")
	}
	run := netfw.IPTables
	_, _ = run("-N", "DOCKER-USER")
	o := Options{Network: "gha-ci", Allow: []string{"192.168.1.5:443"}, Nets: existing(), Host: host(), Run: run, Log: discard()}
	for i := range 2 {
		if _, err := Setup(bg, o); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
		o.Check = true
		if _, err := Setup(bg, o); err != nil {
			t.Fatalf("check %d: %v", i, err)
		}
		o.Check = false
	}
	out, err := run("-S", "DOCKER-USER")
	if err != nil || strings.Count(out, "-j "+netfw.ChainForward) != 1 || strings.Contains(out, "-NEW") {
		t.Fatalf("DOCKER-USER jumps:\n%s %v", out, err)
	}
	if out, _ := run("-S"); strings.Contains(out, "-NEW") {
		t.Fatalf("temporary chain left:\n%s", out)
	}
	if _, err := run("-D", "DOCKER-USER", "-i", "br-gha-ci", "-j", netfw.ChainForward); err != nil {
		t.Fatal(err)
	}
	o.Check = true
	if _, err := Setup(bg, o); err == nil || !strings.Contains(err.Error(), "jump") {
		t.Fatalf("check without the jump: %v", err)
	}
}
