package sandbox_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
)

// Image credentials are checked, used as a feature, never serialized and
// never printed.
func TestImageAuth(t *testing.T) {
	a := sandbox.RegistryAuth{Username: "u", Password: "s3cret"}
	s := sandbox.Spec{Owner: "o", Name: "n", Image: "img", ImageAuth: a}
	if err := s.Validate(); err != nil || !sandbox.SpecFeatures(s).Has(sandbox.FeatureImageAuth) {
		t.Fatalf("%v %v", err, sandbox.SpecFeatures(s))
	}
	b, _ := json.Marshal(s)
	for _, out := range []string{string(b), fmt.Sprint(s), fmt.Sprintf("%+v %#v", s, a)} {
		if strings.Contains(out, "s3cret") {
			t.Fatalf("password leaked: %s", out)
		}
	}
	if a.String() != "{u ***}" || (sandbox.RegistryAuth{}).String() != "{}" {
		t.Fatal(a.String())
	}
	for _, bad := range []sandbox.Spec{
		{Owner: "o", Name: "n", ImageAuth: a},
		{Owner: "o", Name: "n", Image: "img", ImageAuth: sandbox.RegistryAuth{Username: "u"}},
	} {
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "image auth") {
			t.Errorf("%v: %v", bad.ImageAuth, err)
		}
	}
}
