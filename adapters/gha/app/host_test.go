package app

import (
	"context"
	"errors"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/runtime"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/hostrun"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

func TestHostRuntime(t *testing.T) {
	rt, err := RuntimeOf("host")
	if err != nil || rt.Backend != hostrun.Name || rt.Caps.LiveVolumes || rt.Caps.DiskCap || rt.Caps.IOLimits || rt.Caps.ClonedVolumes ||
		!rt.Caps.Sticky || !rt.Caps.DaemonRoot || rt.Caps.Isolation != runtime.IsolationProcess {
		t.Fatalf("%+v %v", rt, err)
	}
	c := testConfig(t)
	c.Run.Runtime = "host"
	if rt, _ := RuntimeFor(c); Confinement(rt.Caps) != "sandbox" {
		t.Fatal(rt.Caps)
	}
	c.Run.Sandbox.Host.Userns = true
	if rt, _ := RuntimeFor(c); Confinement(rt.Caps) != "userns" {
		t.Fatal(rt.Caps)
	}
	if r, _ := RuntimeOf("host"); r.Caps.Isolation != runtime.IsolationProcess {
		t.Fatal("Tune changed the shared entry")
	}
	c.Run.Runtime = "nope"
	if _, err := RuntimeFor(c); err == nil {
		t.Fatal("unknown runtime")
	}
}

func TestHostOptionsOf(t *testing.T) {
	c := testConfig(t)
	if o := HostOptionsOf(c); o.Dir != hostrun.DefaultDir || o.Userns || o.RunMB != 0 {
		t.Fatalf("%+v", o)
	}
	c.Run.Sandbox.Host = config.HostSandboxConf{Dir: "/h", RunMB: 64, Userns: true}
	if o := HostOptionsOf(c); o.Dir != "/h" || !o.Userns || o.RunMB != 64 {
		t.Fatalf("%+v", o)
	}
	if HostSlotsDir("") != hostrun.DefaultDir+"/userns" || HostSlotsDir("/h") != "/h/userns" {
		t.Fatal(HostSlotsDir(""))
	}
	if HostUsernsBlock.Validate() != nil || HostUsernsBlock.Line() != "gha-host-runners:1879048192:4194304" {
		t.Fatal(HostUsernsBlock.Line())
	}
}

// The host runtime builds a hostrun backend from the shared options; its
// claim files live apart from the engine's.
func TestNewHost(t *testing.T) {
	rt, _ := RuntimeOf("host")
	e := &sandboxtest.Engine{}
	state := t.TempDir()
	checked := false
	o := BackendOptions{Engine: engine.Options{Engine: e, Image: "img", StateDir: state},
		Host: HostOptions{Root: &hostrun.Local{Dir: t.TempDir()}, Checks: []func(context.Context) error{
			func(context.Context) error { checked = true; return errors.New("subuid") }}}}
	b, err := rt.New(o)
	if err != nil || b.Name() != hostrun.Name {
		t.Fatal(b, err)
	}
	if err := b.Preflight(bg); err == nil || !checked {
		t.Fatal("checks not run", err)
	}
	if hostStateDir("") != "" || hostStateDir(state) != state+"/hostrun" {
		t.Fatal(hostStateDir(state))
	}
	if _, err := rt.New(BackendOptions{Engine: engine.Options{Engine: e}}); err == nil {
		t.Fatal("no image, no root: accepted")
	}
}
