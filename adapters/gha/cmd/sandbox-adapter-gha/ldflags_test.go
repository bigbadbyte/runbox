package main

import (
	"os"
	"regexp"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/buildinfo"
)

// TestBuildLdflags: every -X target in scripts/build.sh is a string
// variable that exists (a wrong path is silently ignored by the linker).
func TestBuildLdflags(t *testing.T) {
	b, err := os.ReadFile("../../../../scripts/build.sh")
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]*string{
		"buildinfo.Version":                     &buildinfo.Version,
		"adapters/ci/config.DefaultRunnerImage": &config.DefaultRunnerImage,
	}
	got := regexp.MustCompile(`-X \$mod/([^=]+)=`).FindAllStringSubmatch(string(b), -1)
	if len(got) != len(known) {
		t.Fatalf("-X targets %v, want %d", got, len(known))
	}
	for _, m := range got {
		if known[m[1]] == nil {
			t.Errorf("unknown -X target %s", m[1])
		}
	}
	if version != buildinfo.Version {
		t.Fatalf("version %q, buildinfo %q", version, buildinfo.Version)
	}
}
