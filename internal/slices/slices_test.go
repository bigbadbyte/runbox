package slices

import (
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
