package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

const runcYAML = "maxRunners: 1\nrunner:\n  runtime: runc\n  allowedRuntimes: [sysbox-runc, runc]\n"

func runcEngine(labels map[string]string) *sandboxtest.Engine {
	e := &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc", "runc"}}
	e.PutImage(config.DefaultRunnerImage, sandboxtest.Image{ID: "sha256:r", Labels: labels})
	return e
}

// runner.runtime runc: the runner runs confined under runc with the
// image's confine env.
func TestRunRunc(t *testing.T) {
	e := runcEngine(map[string]string{app.LabelContract: "github/v1", app.LabelRuntimes: "sysbox-runc,runc,host"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- run(ctx, []string{"-config", writeConfigExtra(t, "", runcYAML)}, &strings.Builder{}, testDeps(e))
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
	if len(e.Runs()) != 1 {
		t.Fatalf("runs %d", len(e.Runs()))
	}
	c := e.Runs()[0]
	if c.Runtime != "runc" || !c.Security.Unconfined || !slices.Contains(c.Env, app.EnvConfined+"=1") || !c.PrivilegeGain {
		t.Fatalf("container %+v", c)
	}
}

// An image that doesn't list runc, or a daemon without runc, refuses to start.
func TestRunRuncRefused(t *testing.T) {
	for want, e := range map[string]*sandboxtest.Engine{
		`not "runc"`:            runcEngine(nil),
		`"runc" not registered`: {RuntimeList: []string{"sysbox-runc"}},
	} {
		err := run(context.Background(), []string{"-config", writeConfigExtra(t, "", runcYAML)}, &strings.Builder{}, testDeps(e))
		if err == nil || !strings.Contains(err.Error(), want) || len(e.Runs()) != 0 {
			t.Fatalf("want %s: %v, runs %d", want, err, len(e.Runs()))
		}
	}
}

// runner.runtime auto on a host without sysbox: with runc allowed, the
// boot probe picks it; with the default allowedRuntimes the start fails
// with the probe report.
func TestRunAutoFallback(t *testing.T) {
	e := runcEngine(map[string]string{app.LabelContract: "github/v1", app.LabelRuntimes: "sysbox-runc,runc,host"})
	e.RuntimeList = []string{"runc"}
	var out strings.Builder
	d := testDeps(e)
	d.stdout = &out
	err := run(context.Background(), []string{"-config", writeConfig(t, ""), "-check-runtimes"}, &strings.Builder{}, d)
	if err == nil || !strings.Contains(err.Error(), "runner.runtime auto: no runtime") || !strings.Contains(out.String(), "  runc: available\n") {
		t.Fatalf("default allowedRuntimes: %v\n%s", err, out.String())
	}
	out.Reset()
	cfg := writeConfigExtra(t, "", "runner:\n  allowedRuntimes: [sysbox-runc, runc]\n")
	if err := run(context.Background(), []string{"-config", cfg, "-check-runtimes"}, &strings.Builder{}, d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "sysbox-runc: preflight:") || !strings.Contains(out.String(), "profiles:\n  default: runc\n") {
		t.Fatalf("report %q", out.String())
	}
	err = run(context.Background(), []string{"-config", writeConfig(t, "")}, &strings.Builder{}, testDeps(e))
	if err == nil || !strings.Contains(err.Error(), "runtime probe:\n  sysbox-runc: preflight:") || len(e.Runs()) != 0 {
		t.Fatalf("boot: %v", err)
	}
}

// A reload resolves auto from the boot probe: unchanged, no new probes.
func TestReloadKeepsProbe(t *testing.T) {
	running := resolved(t, "")
	running.Probe = config.RuntimeProbe{{Name: "sysbox-runc"}}
	res, err := withGateway(docResolver(nil, fakeEnv()), running)([]byte(reloadBase))
	if err != nil || res.Profiles[0].Run.Runtime != "sysbox-runc" {
		t.Fatalf("%v %v", err, res)
	}
	running.Probe = config.RuntimeProbe{{Name: "sysbox-runc", Err: errors.New("gone")}}
	if _, err := withGateway(docResolver(nil, fakeEnv()), running)([]byte(reloadBase)); err == nil {
		t.Fatal("auto without a runnable runtime accepted")
	}
}

// -check-runtimes fails when the engine can't be opened.
func TestCheckRuntimesEngineError(t *testing.T) {
	d := testDeps(newEngine())
	d.newEngine = func() (engine.Engine, error) { return nil, errors.New("no docker") }
	err := run(context.Background(), []string{"-config", writeConfig(t, ""), "-check-runtimes"}, &strings.Builder{}, d)
	if err == nil || !strings.Contains(err.Error(), "no docker") {
		t.Fatal(err)
	}
}

func TestProberUnknown(t *testing.T) {
	if err := (backends{}).prober(context.Background(), nil, config.Default())("kata"); err == nil || !strings.Contains(err.Error(), "not built in") {
		t.Fatal(err)
	}
}
