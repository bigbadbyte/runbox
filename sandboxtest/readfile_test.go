package sandboxtest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// The fake engine serves files set per container; missing files,
// containers and injected errors fail.
func TestEngineReadFile(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{}
	id, err := e.Run(ctx, engine.Container{Name: "a"})
	if err != nil {
		t.Fatal(err)
	}
	e.SetFile("a", "/f", []byte("x"))
	e.SetFile(id, "/g", []byte("y"))
	e.SetFile("missing", "/f", []byte("z"))
	if b, err := e.ReadFile(ctx, id, "/f"); err != nil || string(b) != "x" {
		t.Fatalf("%q %v", b, err)
	}
	if b, err := e.ReadFile(ctx, "a", "/g"); err != nil || string(b) != "y" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := e.ReadFile(ctx, id, "/none"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := e.ReadFile(ctx, "missing", "/f"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing container: %v", err)
	}
	e.Errs = map[string]error{"read": errors.New("boom")}
	if _, err := e.ReadFile(ctx, id, "/f"); err == nil {
		t.Fatal("injected error ignored")
	}
}

// The fake sandbox serves files set on it; its store finds live ones.
func TestSandboxReadFile(t *testing.T) {
	ctx := context.Background()
	st := &sandboxtest.Store{}
	b := &sandboxtest.Backend{Store: st}
	sb, err := b.Create(ctx, sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	fake := st.Sandbox(sb.ID())
	if fake == nil || st.Sandbox("o/none") != nil {
		t.Fatal("store lookup")
	}
	fake.SetFile("/f", []byte("x"))
	if got, err := fake.ReadFile(ctx, "/f"); err != nil || string(got) != "x" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := fake.ReadFile(ctx, "/none"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := sb.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fake.ReadFile(ctx, "/f"); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("removed: %v", err)
	}
	if st.Sandbox(sb.ID()) != nil {
		t.Fatal("removed sandbox still found")
	}
}
