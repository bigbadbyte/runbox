package sandboxtest

import (
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/seams"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/safefs"
)

func TestBridgeSeams(t *testing.T) {
	t.Cleanup(func() { _ = BridgeSeams(nil, nil) })
	path := "/fixture"
	var fault func(stage, dir string, mounts []string) []string
	if err := BridgeSeams(func() string { return path }, func() func(string, string, []string) []string { return fault }); err != nil {
		t.Fatal(err)
	}
	if seams.MountInfo() != "/fixture" {
		t.Fatal("bridged mount table not used")
	}
	if safefs.FaultActive() {
		t.Fatal("a nil caller fault must mean no fault")
	}
	fault = func(string, string, []string) []string { return nil }
	if !safefs.FaultActive() || safefs.Fault("s", "/d", []string{"a"}) != nil {
		t.Fatal("caller fault not used")
	}
	if err := BridgeSeams(nil, nil); err != nil || safefs.FaultActive() || seams.MountInfo() != seams.MountInfoPath {
		t.Fatal("bridge not removed")
	}
}

func TestBridgeSeamsRefusedOutsideTests(t *testing.T) {
	old := inTestBinary
	inTestBinary = func() bool { return false }
	t.Cleanup(func() { inTestBinary = old })
	if err := BridgeSeams(func() string { return "/x" }, nil); err == nil {
		t.Fatal("must refuse outside a test binary")
	}
	if seams.MountInfo() != seams.MountInfoPath {
		t.Fatal("refused bridge must change nothing")
	}
}
