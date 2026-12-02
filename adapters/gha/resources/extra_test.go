package resources

import (
	"path/filepath"
	"strings"
	"testing"
)

// The host reader, the nested cgroup path, image shortening and the log
// summary.
func TestHelpers(t *testing.T) {
	if r := NewReader(); r.Root != "/sys/fs/cgroup" || r.Proc != "/proc" {
		t.Fatalf("reader: %+v", r)
	}
	r := &Reader{Root: t.TempDir()}
	if got, want := r.NestedCgroupDir("abc", "def"), filepath.Join(r.Root, "system.slice", "docker-abc.scope", "docker", "def"); got != want {
		t.Fatalf("nested dir %s, want %s", got, want)
	}
	for in, want := range map[string]string{
		"docker.io/library/alpine:3": "alpine:3",
		"docker.io/o/x":              "o/x",
		"sha256:0123456789abcdef00":  "sha256:0123456789ab",
		"ghcr.io/o/x":                "ghcr.io/o/x",
	} {
		if got := NormImage(in); got != want {
			t.Errorf("NormImage(%s) = %s, want %s", in, got, want)
		}
	}
	s := &Sample{CPUUserSec: 1.5, Memory: map[string]float64{"anon": 3}, MemPeak: 4}
	if got := s.String(); !strings.Contains(got, "user=1.5s") || !strings.Contains(got, "anon=3 peak=4") {
		t.Fatalf("summary %q", got)
	}
	if n, err := DirSize(filepath.Join(r.Root, "missing")); n != 0 || err != nil {
		t.Fatalf("missing dir: %d %v", n, err)
	}
}
