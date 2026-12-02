package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

const stickyYAML = "maxRunners: 1\nrunner:\n  sticky:\n    enabled: true\n"

// -sticky-reset drops the kept image and volume under gha-scaleset's names.
func TestStickyReset(t *testing.T) {
	e := newEngine()
	e.PutImage(app.KeepPrefix+"/gha.default_acme:latest", sandboxtest.Image{ID: "sha256:k"})
	var out strings.Builder
	d := testDeps(e)
	d.stdout = &out
	if err := run(context.Background(), stickyArgs(t), &strings.Builder{}, d); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Images()[app.KeepPrefix+"/gha.default_acme:latest"]; ok {
		t.Fatal("kept image left")
	}
	if out.String() != "profile default: sticky state default_acme dropped\n" {
		t.Fatalf("out %q", out.String())
	}
}

func TestStickyResetOffAndErrors(t *testing.T) {
	var out strings.Builder
	d := testDeps(newEngine())
	d.stdout = &out
	if err := run(context.Background(), []string{"-config", writeConfig(t, ""), "-sticky-reset", "-profile", "default"}, &strings.Builder{}, d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "runner.sticky is off") {
		t.Fatalf("out %q", out.String())
	}
	e := newEngine()
	e.PutImage(app.KeepPrefix+"/gha.default_acme:latest", sandboxtest.Image{ID: "sha256:k"})
	e.Errs = map[string]error{"rmi": errors.New("in use")}
	err := run(context.Background(), stickyArgs(t), &strings.Builder{}, testDeps(e))
	if err == nil || !strings.Contains(err.Error(), "profile default") {
		t.Fatalf("rmi: %v", err)
	}
	d = testDeps(newEngine())
	d.newEngine = func() (engine.Engine, error) { return nil, errors.New("no docker") }
	if err := run(context.Background(), stickyArgs(t), &strings.Builder{}, d); err == nil {
		t.Fatal("engine error ignored")
	}
}

// A sticky run labels the runner kept and mounts the kept Docker volume.
func TestRunSticky(t *testing.T) {
	e := newEngine()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- run(ctx, []string{"-config", writeConfigExtra(t, "", stickyYAML)}, &strings.Builder{}, testDeps(e))
	}()
	for range 400 {
		if len(e.Runs()) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	runs := e.Runs()
	if len(runs) != 1 {
		t.Fatalf("runs %d", len(runs))
	}
	c := runs[0]
	want := engine.NamedVolume{Name: app.KeepPrefix + "-gha.default_acme-docker", Target: "/var/lib/docker"}
	if !c.PrivilegeGain {
		t.Fatal("runner without privilege gain: sudo fails")
	}
	if c.Labels[engine.LabelKeep] != "default_acme" || !slices.Contains(c.Volumes, want) {
		t.Fatalf("container labels %v volumes %+v", c.Labels, c.Volumes)
	}
}

// -kill-busy-on-exit removes every runner on shutdown, even a young one.
func TestRunKillBusyOnExit(t *testing.T) {
	e := newEngine()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- run(ctx, []string{"-config", writeConfig(t, ""), "-kill-busy-on-exit"}, &strings.Builder{}, testDeps(e))
	}()
	for range 400 {
		if len(e.Runs()) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if left, _ := e.List(context.Background(), map[string]string{}); len(left) != 0 {
		t.Fatalf("runners left: %+v", left)
	}
}

func stickyArgs(t *testing.T) []string {
	t.Helper()
	return []string{"-config", writeConfigExtra(t, "", stickyYAML), "-sticky-reset", "-profile", "default"}
}
