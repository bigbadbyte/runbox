package testutil

import (
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/runtime"
)

func TestRegisterGHARuntimes(t *testing.T) {
	RegisterGHARuntimes()
	RegisterGHARuntimes() // idempotent
	for _, r := range GHARuntimes {
		if c, ok := runtime.CapabilitiesOf(r.Name); !ok || c != r.Caps {
			t.Errorf("%s: %v %+v", r.Name, ok, c)
		}
	}
}
