package app

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/slices"
)

func oneProfile(c *config.Config) *config.Resolved {
	return &config.Resolved{Profiles: []config.Profile{{ID: config.DefaultProfile, Config: c}}}
}

// Slices only with limits.* or a min (gha-scaleset limitsUsed).
func TestSlicesUsed(t *testing.T) {
	if r := oneProfile(config.Default()); SlicesUsed(r) || RunnerSlice(r, config.DefaultProfile) != "" {
		t.Fatal("no limits: no slices")
	}
	for name, mut := range map[string]func(r *config.Resolved){
		"root cpus":   func(r *config.Resolved) { r.Limits.CPUs = 4 },
		"root memory": func(r *config.Resolved) { r.Limits.MemoryMB = 1024 },
		"prof cpus":   func(r *config.Resolved) { r.Profiles[0].Config.Limits.CPUs = 1 },
		"prof memory": func(r *config.Resolved) { r.Profiles[0].Config.Limits.MemoryMB = 1 },
		"min":         func(r *config.Resolved) { r.Profiles[0].Config.Run.Resources.Min.MemoryMB = 1 },
	} {
		r := oneProfile(config.Default())
		mut(r)
		if RunnerSlice(r, config.DefaultProfile) != "gha-runners-default.slice" {
			t.Errorf("%s: slice %q", name, RunnerSlice(r, config.DefaultProfile))
		}
	}
}

// Protection only with a min: root memory.low = allocatable memory, weight
// vs system.slice from the reserve, profiles pass protection down.
func TestSlicesProtection(t *testing.T) {
	c := config.Default()
	r := oneProfile(c)
	r.Host.Capacity.CPUs, r.Host.Capacity.MemoryMB = 16, 65536
	r.Host.Reserve.CPUs, r.Host.Reserve.MemoryMB = 2, 8192
	if low, w, p := SlicesProtection(r); low != 0 || w != 0 || p != 0 {
		t.Fatalf("no min: %d %d %d", low, w, p)
	}
	c.Run.Resources.Min.CPUs = 1
	if low, w, p := SlicesProtection(r); low != 57344 || w != 700 || p != -1 {
		t.Fatalf("protection low=%d weight=%d profile=%d", low, w, p)
	}
	r.Host.Reserve.CPUs = 0
	if _, w, _ := SlicesProtection(r); w != 0 {
		t.Fatalf("no CPU reserve: weight %d", w)
	}
}

// SetupSlices writes the root and profile units and restarts them; nothing
// without limits; systemctl errors fail it.
func TestSetupSlices(t *testing.T) {
	slices.Dir = t.TempDir()
	var calls []string
	x := func(a ...string) error { calls = append(calls, strings.Join(a, " ")); return nil }
	log := slog.New(slog.DiscardHandler)
	if err := SetupSlices(oneProfile(config.Default()), x, log); err != nil || calls != nil {
		t.Fatalf("no limits: %v %v", calls, err)
	}
	c := config.Default()
	c.Limits.CPUs = 2
	r := oneProfile(c)
	r.Limits.MemoryMB = 8192
	if err := SetupSlices(r, x, log); err != nil || len(calls) != 3 {
		t.Fatalf("calls %v %v", calls, err)
	}
	root, _ := os.ReadFile(filepath.Join(slices.Dir, slices.Root))
	prof, _ := os.ReadFile(filepath.Join(slices.Dir, "gha-runners-default.slice"))
	if !strings.Contains(string(root), "MemoryMax=8192M") || !strings.Contains(string(prof), "CPUQuota=200%") {
		t.Fatalf("units:\n%s\n%s", root, prof)
	}
	fail := func(...string) error { return errors.New("no systemd") }
	if err := SetupSlices(r, fail, log); err == nil || !strings.Contains(err.Error(), "runner slices: no systemd") {
		t.Fatalf("systemctl error: %v", err)
	}
}

func TestSystemctlError(t *testing.T) {
	if err := Systemctl("--no-such-flag-sandbox-test"); err == nil || !strings.Contains(err.Error(), "systemctl --no-such-flag-sandbox-test") {
		t.Fatalf("err %v", err)
	}
}

// The slice reaches the runner spec as its cgroup parent.
func TestPrepareSlice(t *testing.T) {
	c := admCfg(t, "")
	var s sandbox.Spec
	if err := hubCfg(c, nil, Runtimes[0], RunnerHost{Slice: "gha-runners-default.slice"}).Profiles[Profile].Prepare(bg, hub.Resolved{}, &s); err != nil {
		t.Fatal(err)
	}
	if s.Limits.Parent != "gha-runners-default.slice" {
		t.Fatalf("parent %q", s.Limits.Parent)
	}
}
