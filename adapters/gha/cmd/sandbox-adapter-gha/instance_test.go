package main

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/instance"
	"github.com/bigbadbyte/runbox/adapters/ci/netfw"
	"github.com/bigbadbyte/runbox/adapters/ci/netsetup/dockernet"
	"github.com/bigbadbyte/runbox/adapters/ci/resources"
	"github.com/bigbadbyte/runbox/adapters/ci/slices"
	"github.com/bigbadbyte/runbox/adapters/ci/stage"
)

func TestInstanceName(t *testing.T) {
	env := fakeEnv(instanceEnv + "=fromenv")
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "fromenv"},
		{[]string{"-check", "-instance", "dev"}, "dev"},
		{[]string{"--instance=dev2"}, "dev2"},
		{[]string{"-config", "x", "--", "-instance", "no"}, "fromenv"},
		{[]string{"instance", "no"}, "fromenv"},
	} {
		if got, err := instanceName(c.args, env); err != nil || got != c.want {
			t.Errorf("%v: %q %v", c.args, got, err)
		}
	}
	if _, err := instanceName([]string{"-instance"}, fakeEnv()); err == nil {
		t.Fatal("missing value accepted")
	}
}

// A named instance moves every host-wide name; Default restores
// gha-scaleset's.
func TestApplyInstance(t *testing.T) {
	t.Cleanup(func() { _ = applyInstance(instance.Default) })
	d := deps{env: fakeEnv(instanceEnv + "=rbxdev")}
	if err := selectInstance(nil, &d); err != nil {
		t.Fatal(err)
	}
	c := config.Default()
	got := []string{d.prefix, app.KeepPrefix, app.HostUnitPrefix, app.HostUsernsBlock.Owner, app.DiskDirs[0], slices.Root,
		slices.ProfileSlice("p"), resources.HostUnit("0123456789abcdef"), netfw.ChainForward, netfw.ChainHost, dockernet.LabelManaged,
		stage.Dir, defaultStateDir, docFileFor(""), c.Run.Network, c.Run.Sandbox.Host.Dir, c.DNS.Control, c.RegistryCache.Control,
		c.RegistryCache.Dir}
	for i, s := range got {
		if !strings.Contains(strings.ToLower(s), "rbxdev") {
			t.Errorf("name %d = %q: not the instance's", i, s)
		}
	}
	if switchGuard {
		t.Fatal("switch guard on for a named instance")
	}
	if err := applyInstance(instance.Default); err != nil {
		t.Fatal(err)
	}
	if slices.Root != "gha-runners.slice" || netfw.ChainForward != "GHA-CI" || config.Default().Run.Network != "gha-ci" ||
		resources.HostUnit("0123456789ab") != "gha-host-runner-0123456789ab" || !switchGuard || stage.Dir != instance.Default.StageDir {
		t.Fatal("default not restored")
	}
}

func TestRunRefusesBadInstance(t *testing.T) {
	t.Cleanup(func() { _ = applyInstance(instance.Default) })
	err := run(context.Background(), []string{"-instance", "gha", "-version"}, io.Discard, deps{env: fakeEnv(), stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatal(err)
	}
}

// -instance runbox1: runbox 1.0's names, metrics and runner names included.
func TestApplyRunbox1(t *testing.T) {
	t.Cleanup(func() { _ = applyInstance(instance.Default) })
	d := deps{env: fakeEnv()}
	if err := selectInstance([]string{"-instance", "runbox1"}, &d); err != nil {
		t.Fatal(err)
	}
	c := config.Default()
	if netfw.ChainForward != "RUNBOX" || netfw.ChainHost != "RUNBOX-IN" || slices.Root != "runbox-runners.slice" ||
		metricNS != "runbox" || c.DNS.Control != "/run/runbox-dns/control.sock" || !switchGuard {
		t.Fatalf("%s %s %s %s %s", netfw.ChainForward, slices.Root, metricNS, c.DNS.Control, dockernet.LabelManaged)
	}
	c.Name = "acme"
	_ = c.Finalize()
	if c.Run.NamePrefix != "rbx-acme-" {
		t.Fatalf("name prefix %q", c.Run.NamePrefix)
	}
	if err := applyInstance(instance.Default); err != nil || metricNS != "" {
		t.Fatal("default not restored", err)
	}
}

// metrics.legacyNames: on by default under runbox1 (gha_scaleset_* too, as
// runbox 1.0); the default instance has no previous namespace.
func TestRunbox1LegacyMetricNames(t *testing.T) {
	t.Cleanup(func() { _ = applyInstance(instance.Default) })
	if err := applyInstance(instance.Runbox1); err != nil {
		t.Fatal(err)
	}
	if !config.Default().Metrics.LegacyNames || alsoNS(true) != "gha_scaleset" || alsoNS(false) != "" {
		t.Fatalf("runbox1: also %q", alsoNS(true))
	}
	if err := applyInstance(instance.Default); err != nil {
		t.Fatal(err)
	}
	if config.Default().Metrics.LegacyNames || alsoNS(true) != "" {
		t.Fatal("default: no legacy names")
	}
}
