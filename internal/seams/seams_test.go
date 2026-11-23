package seams

import "testing"

func TestDefaultsAndBridge(t *testing.T) {
	t.Cleanup(func() { Bridge(nil, nil); TeardownFault = nil })
	if MountInfo() != MountInfoPath || Fault() != nil {
		t.Fatal("defaults")
	}
	path := ""
	var bridged FaultFunc
	Bridge(func() string { return path }, func() FaultFunc { return bridged })
	if MountInfo() != MountInfoPath || Fault() != nil {
		t.Fatal("empty bridged values fall back to the defaults")
	}
	path = "/fixture"
	bridged = func(string, string, []string) []string { return []string{"b"} }
	if MountInfo() != "/fixture" || Fault()("", "", nil)[0] != "b" {
		t.Fatal("bridged values must be used")
	}
	TeardownFault = func(string, string, []string) []string { return []string{"own"} }
	if Fault()("", "", nil)[0] != "own" {
		t.Fatal("the module's own fault wins")
	}
}
