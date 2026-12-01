package sandbox_test

import (
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

func TestValidKeepName(t *testing.T) {
	for _, s := range []string{"a", "gha_acme", "p.ci-1", "a--b", "a__b", strings.Repeat("a", 100)} {
		if !sandbox.ValidKeepName(s) {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range []string{"", "A", "-a", "a-", "a___b", "a._b", "a/b", "a:b", strings.Repeat("a", 101)} {
		if sandbox.ValidKeepName(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestSpecKeep(t *testing.T) {
	ok := sandbox.Spec{Owner: "o", Name: "n", Keep: sandbox.Keep{Key: "k", Volumes: []sandbox.KeepVolume{{Name: "docker", Target: "/var/lib/docker"}}}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if !sandbox.SpecFeatures(ok).Has(sandbox.FeatureKeep) || sandbox.SpecFeatures(sandbox.Spec{}).Has(sandbox.FeatureKeep) {
		t.Fatal("feature")
	}
	bad := sandbox.Spec{Owner: "O", Name: "n", Mounts: []sandbox.Mount{{Source: "/s", Target: "/m"}}, Keep: sandbox.Keep{Key: "K", Volumes: []sandbox.KeepVolume{
		{Name: "v", Target: "/m"}, {Name: "v", Target: "rel"}, {Name: "w", Target: "/"},
	}}}
	err := bad.Validate()
	for _, m := range []string{`keep key "K"`, `owner "O" can't keep`, `keep volume target "/m"`, `keep volume name "v"`, `keep volume target "rel"`, `keep volume target "/"`} {
		if err == nil || !strings.Contains(err.Error(), m) {
			t.Errorf("error %v lacks %q", err, m)
		}
	}
	if err := (sandbox.Spec{Owner: "o", Name: "n", Keep: sandbox.Keep{Volumes: []sandbox.KeepVolume{{Name: "v", Target: "/v"}}}}).Validate(); err == nil ||
		!strings.Contains(err.Error(), "need a keep key") {
		t.Fatalf("volumes without key: %v", err)
	}
}
