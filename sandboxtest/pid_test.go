package sandboxtest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// The fake engine reports a pid for running containers only.
func TestEnginePid(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{}
	id, err := e.Run(ctx, engine.Container{Name: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if pid, err := e.Pid(ctx, id); err != nil || pid <= 1000 {
		t.Fatalf("%d %v", pid, err)
	}
	e.Put("stopped", nil, false)
	if _, err := e.Pid(ctx, "stopped"); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatalf("stopped: %v", err)
	}
	if _, err := e.Pid(ctx, "missing"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	e.Errs = map[string]error{"pid": errors.New("boom")}
	if _, err := e.Pid(ctx, id); err == nil {
		t.Fatal("injected error ignored")
	}
}

// The fake sandbox reports FakePid until stopped or removed.
func TestSandboxInitPid(t *testing.T) {
	ctx := context.Background()
	b := &sandboxtest.Backend{}
	sb, err := b.Create(ctx, sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	p := sb.(sandbox.Pider)
	if pid, err := p.InitPid(ctx); err != nil || pid != sandboxtest.FakePid {
		t.Fatalf("%d %v", pid, err)
	}
	if err := sb.Stop(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.InitPid(ctx); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatalf("stopped: %v", err)
	}
	if err := sb.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.InitPid(ctx); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("removed: %v", err)
	}
}
