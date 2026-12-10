package main

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/instance"
	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup/dockernet"
	"github.com/bigbadbyte/runbox/adapters/gha/resources"
	"github.com/bigbadbyte/runbox/adapters/gha/slices"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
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
