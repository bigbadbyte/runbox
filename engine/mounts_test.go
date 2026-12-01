package engine_test

import (
	"errors"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// A receiving mount reaches the engine as such.
func TestReceiveMount(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	if _, err := b.Create(bg, sandbox.Spec{Owner: "gha", Name: "m1", Mounts: []sandbox.Mount{{Source: "/s", Target: "/mnt/s", Receive: true}}}); err != nil {
		t.Fatal(err)
	}
	if m := e.Runs()[0].Mounts; len(m) != 1 || !m[0].Receive {
		t.Fatalf("receive mount not passed on: %+v", m)
	}
	if !b.Features().Has(sandbox.FeatureMountsReceive) {
		t.Fatal("engine backends receive mounts")
	}
}

// A sandbox reports its own container's init pid; foreign and stopped
// ones are refused, an engine without pids is ErrUnsupported.
func TestSandboxInitPid(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	sb, err := b.Create(bg, sandbox.Spec{Owner: "gha", Name: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	p := sb.(sandbox.Pider)
	if pid, err := p.InitPid(bg); err != nil || pid <= 1000 {
		t.Fatalf("%d %v", pid, err)
	}
	e.SetLabel(sb.ID(), engine.LabelOwner, "someone")
	if _, err := p.InitPid(bg); !errors.Is(err, sandbox.ErrForeign) {
		t.Fatalf("foreign: %v", err)
	}
	e.SetLabel(sb.ID(), engine.LabelOwner, "gha")
	if err := sb.Stop(bg, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.InitPid(bg); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatalf("stopped: %v", err)
	}
	q := newBackend(t, nil, func(c *engine.Config) { c.Engine = plainEngine{&sandboxtest.Engine{}} })
	sb2, err := q.Create(bg, sandbox.Spec{Owner: "gha", Name: "p2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sb2.(sandbox.Pider).InitPid(bg); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("no pids: %v", err)
	}
}
