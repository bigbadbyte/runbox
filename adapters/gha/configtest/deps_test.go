package configtest

import (
	"os/exec"
	"strings"
	"testing"
)

// RFC 002: the generic CI layer imports nothing GitHub-specific; only the
// GitHub driver and the binary that picks it may.
var githubOnly = []string{"github.com/actions/scaleset", "/adapters/gha/driver/github"}

var mayUseGitHub = map[string]bool{
	"github.com/bigbadbyte/runbox/adapters/gha/driver/github":           true,
	"github.com/bigbadbyte/runbox/adapters/gha/cmd/sandbox-adapter-gha": true,
}

func TestGenericLayerDeps(t *testing.T) {
	if testing.Short() {
		t.Skip("go list")
	}
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}: {{join .Deps \" \"}}", "../...").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	seen := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		pkg, deps, _ := strings.Cut(line, ": ")
		if mayUseGitHub[pkg] {
			seen++
		}
		if !strings.HasPrefix(pkg, "github.com/bigbadbyte/runbox/adapters/gha/") || mayUseGitHub[pkg] {
			continue
		}
		for _, d := range strings.Fields(deps) {
			for _, g := range githubOnly {
				if strings.Contains(d, g) {
					t.Errorf("%s imports %s", pkg, d)
				}
			}
		}
	}
	// sanity: go list saw the module (the moved packages: adapters/ci/ci/deps_test.go)
	if seen != len(mayUseGitHub) {
		t.Fatalf("go list saw %d of %d expected packages", seen, len(mayUseGitHub))
	}
}
