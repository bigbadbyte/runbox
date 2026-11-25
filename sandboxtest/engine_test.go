package sandboxtest_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func newEngineBackend(o engine.Options) (*engine.Backend, error) {
	return engine.New(engine.Config{Name: "fake", Runtime: "fake-runc", Options: o})
}

func TestEngineHarnessPassesContract(t *testing.T) {
	sandboxtest.Contract(t, sandboxtest.EngineHarness(newEngineBackend))
}

func TestEngineContainers(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{}
	id, err := e.Run(ctx, engine.Container{Name: "a", Labels: map[string]string{"k": "v"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, engine.Container{Name: "a"}); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if len(e.Runs()) != 1 {
		t.Fatalf("runs: %+v", e.Runs())
	}
	e.Put("b", nil, false)
	e.SetLabel("b", "k", "w")
	e.SetLabel("missing", "k", "w")
	st, err := e.Inspect(ctx, id) // by id
	if err != nil || st.Name != "a" || !st.Running {
		t.Fatalf("inspect by id: %+v %v", st, err)
	}
	if st, _ := e.Inspect(ctx, "b"); st.Labels["k"] != "w" || st.Running {
		t.Fatalf("inspect b: %+v", st)
	}
	if _, err := e.Inspect(ctx, "nope"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("inspect missing: %v", err)
	}
}

func TestEngineList(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{}
	e.Put("a", map[string]string{"k": "v"}, true)
	e.Put("b", nil, false)
	all, _ := e.List(ctx, nil)
	some, _ := e.List(ctx, map[string]string{"k": "v"})
	if len(all) != 2 || len(some) != 1 || some[0].Name != "a" {
		t.Fatalf("list: %+v / %+v", all, some)
	}
}

func TestEngineMissingAndStopped(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{}
	e.Put("a", nil, true)
	e.Put("b", nil, false)
	if err := e.Stop(ctx, "nope", 0); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("stop missing: %v", err)
	}
	if err := e.Remove(ctx, "nope"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("remove missing: %v", err)
	}
	if _, err := e.Wait(ctx, "nope"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("wait missing: %v", err)
	}
	if code, err := e.Wait(ctx, "b"); err != nil || code != 137 {
		t.Fatalf("wait stopped: %d %v", code, err)
	}
	if err := e.Remove(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := e.Stop(ctx, "b", time.Second); err != nil {
		t.Fatalf("stop of a stopped container: %v", err)
	}
}

func TestEngineExec(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{Handler: func(_ context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		_, _ = p.Stdout.Write([]byte("out"))
		_, _ = p.Stderr.Write([]byte("err"))
		return sandbox.ExitStatus{Code: 3}, nil
	}}
	e.Put("run", nil, true)
	e.Put("dead", nil, false)
	var out, errb bytes.Buffer
	p, err := e.Exec(ctx, "run", engine.ExecSpec{Args: []string{"x"}, Stdout: &out, Stderr: &errb})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := p.Wait(ctx); err != nil || st.Code != 3 || out.String() != "out" || errb.String() != "err" {
		t.Fatalf("%+v %v %q %q", st, err, out.String(), errb.String())
	}
	if _, err := e.Exec(ctx, "dead", engine.ExecSpec{Args: []string{"x"}}); err == nil {
		t.Fatal("exec in a stopped container")
	}
	if _, err := e.Exec(ctx, "nope", engine.ExecSpec{Args: []string{"x"}}); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("exec missing: %v", err)
	}
}

func TestEngineDaemonAndErrors(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{RuntimeList: []string{"runc"}}
	if rt, err := e.Runtimes(ctx); err != nil || len(rt) != 1 || rt[0] != "runc" {
		t.Fatalf("runtimes: %v %v", rt, err)
	}
	if err := e.EnsureImage(ctx, "img"); err != nil {
		t.Fatal(err)
	}
	e.Put("c", nil, true)
	boom := errors.New("boom")
	e.Errs = map[string]error{}
	for _, op := range []string{"run", "inspect", "list", "stop", "remove", "wait", "exec", "runtimes", "image"} {
		e.Errs[op] = boom
	}
	calls := map[string]error{"image": e.EnsureImage(ctx, "img")}
	_, calls["run"] = e.Run(ctx, engine.Container{Name: "x"})
	_, calls["inspect"] = e.Inspect(ctx, "c")
	_, calls["list"] = e.List(ctx, nil)
	calls["stop"] = e.Stop(ctx, "c", 0)
	calls["remove"] = e.Remove(ctx, "c")
	_, calls["wait"] = e.Wait(ctx, "c")
	_, calls["exec"] = e.Exec(ctx, "c", engine.ExecSpec{})
	_, calls["runtimes"] = e.Runtimes(ctx)
	for op, err := range calls {
		if !errors.Is(err, boom) {
			t.Errorf("%s: %v", op, err)
		}
	}
	delete(e.Errs, "remove")
	if err := e.Remove(ctx, "c"); !errors.Is(err, boom) {
		t.Fatalf("remove must stop first: %v", err)
	}
}
