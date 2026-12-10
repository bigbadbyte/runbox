package ci_test

import (
	"os/exec"
	"strings"
	"testing"
)

// RFC 002: the generic CI layer (this module) imports nothing GitHub- or
// gha-specific.
var forbidden = []string{"github.com/actions/scaleset", "/drivers/github", "/driver/github", "runbox/adapters/gha"}

func TestModuleDeps(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-test", "../...").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	for _, d := range strings.Fields(string(out)) {
		for _, f := range forbidden {
			if strings.Contains(d, f) {
				t.Errorf("adapters/ci depends on %s", d)
			}
		}
	}
}
