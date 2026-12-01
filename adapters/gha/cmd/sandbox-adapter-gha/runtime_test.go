package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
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
