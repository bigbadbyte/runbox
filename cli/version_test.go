package cli

import (
	"testing"

	"github.com/bigbadbyte/runbox/buildinfo"
)

func TestVersion(t *testing.T) {
	old := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = old })
	buildinfo.Version = "0.0.1-test"
	for _, arg := range []string{"version", "-version", "--version"} {
		if r := run(t, Root(), "", arg); r.code != ExitOK || r.stdout != "0.0.1-test\n" {
			t.Fatalf("%s: %+v", arg, r)
		}
	}
}
