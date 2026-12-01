package slices

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsure(t *testing.T) {
	Dir = t.TempDir()
	var calls []string
	x := func(a ...string) error { calls = append(calls, strings.Join(a, " ")); return nil }
	got, err := Ensure(x, Limits{CPUs: 12, MemoryMB: 49152}, map[string]Limits{"default": {}, "gloss-2": {CPUs: 1.5}})
	if err != nil {
		t.Fatal(err)
	}
	if got["default"] != "gha-runners-default.slice" || got["gloss-2"] != "gha-runners-gloss_2.slice" {
		t.Fatalf("names: %v", got)
	}
	root, _ := os.ReadFile(filepath.Join(Dir, Root))
	if !strings.Contains(string(root), "CPUQuota=1200%") || !strings.Contains(string(root), "MemoryMax=49152M") {
		t.Fatalf("root unit:\n%s", root)
	}
	g, _ := os.ReadFile(filepath.Join(Dir, "gha-runners-gloss_2.slice"))
	if !strings.Contains(string(g), "CPUQuota=150%") || strings.Contains(string(g), "MemoryMax") {
		t.Fatalf("profile unit:\n%s", g)
	}
	d, _ := os.ReadFile(filepath.Join(Dir, "gha-runners-default.slice"))
	if strings.Contains(string(d), "CPUQuota") {
		t.Fatalf("no limits must write no quota:\n%s", d)
	}
	if calls[0] != "daemon-reload" || len(calls) != 4 {
		t.Fatalf("calls: %v", calls)
	}
	if _, err := Ensure(x, Limits{}, map[string]Limits{"a-b": {}, "a_b": {}}); err == nil {
		t.Fatal("slice name collision accepted")
	}
}

// rfc GHA-011: memory.low only protects runners inside a protected parent.
func TestProtectionUnits(t *testing.T) {
	got := unit("x", Limits{MemoryLowMB: 49152, CPUWeight: 1500})
	for _, want := range []string{"MemoryLow=49152M\n", "CPUWeight=1500\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("root unit lacks %q:\n%s", want, got)
		}
	}
	if got := unit("p", Limits{MemoryLowMB: -1}); !strings.Contains(got, "MemoryLow=infinity\n") {
		t.Errorf("profile unit must pass protection down:\n%s", got)
	}
	if got := unit("none", Limits{}); strings.Contains(got, "MemoryLow") || strings.Contains(got, "CPUWeight") {
		t.Errorf("no protection must not be written:\n%s", got)
	}
}

// Errors from the unit dir, the files and systemctl fail Ensure.
func TestEnsureErrors(t *testing.T) {
	ok := func(...string) error { return nil }
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	Dir = filepath.Join(f, "sub")
	if _, err := Ensure(ok, Limits{}, nil); err == nil {
		t.Fatal("unit dir under a file accepted")
	}
	Dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(Dir, Root), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(ok, Limits{}, nil); err == nil {
		t.Fatal("unwritable unit accepted")
	}
	Dir = t.TempDir()
	for _, fail := range []string{"daemon-reload", "restart"} {
		x := func(a ...string) error {
			if a[0] == fail {
				return errors.New(fail)
			}
			return nil
		}
		if _, err := Ensure(x, Limits{}, map[string]Limits{"a": {}}); err == nil || err.Error() != fail {
			t.Errorf("%s: %v", fail, err)
		}
	}
}
