package runtime

import (
	"strings"
	"testing"
)

func TestRegistry(t *testing.T) {
	Register("zz-b", Capabilities{Isolation: IsolationVM})
	Register("zz-a", Capabilities{Sticky: true})
	if c, ok := CapabilitiesOf("zz-b"); !ok || c.Isolation != IsolationVM {
		t.Fatalf("zz-b: %+v %v", c, ok)
	}
	if _, ok := CapabilitiesOf("missing"); ok {
		t.Fatal("missing runtime found")
	}
	if got := strings.Join(Names(), ","); !strings.Contains(got, "zz-a,zz-b") {
		t.Fatalf("names %s", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate did not panic")
		}
	}()
	Register("zz-a", Capabilities{})
}
