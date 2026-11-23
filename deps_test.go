package sandbox_test

import (
	"os/exec"
	"strings"
	"testing"
)

// The module must stay free of its callers (RFC 057 acceptance criteria):
// nothing may import wisp or gha-scaleset.
func TestNoCallerImports(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go tool not on PATH")
	}
	out, err := exec.Command("go", "list", "-deps", "-test", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		if strings.HasPrefix(dep, "wisp/") || dep == "wisp" || strings.Contains(dep, "gha-scaleset") {
			t.Errorf("forbidden dependency %s", dep)
		}
	}
}
