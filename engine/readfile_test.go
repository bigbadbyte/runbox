package engine_test

import (
	"errors"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// plainEngine hides the fake's ReadFile: an engine that can't copy files.
type plainEngine struct{ engine.Engine }

// A sandbox reads its own container's files; a foreign or removed one is
// refused, and an engine without file copy reports ErrUnsupported.
func TestSandboxReadFile(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	sb, err := b.Create(bg, sandbox.Spec{Owner: "gha", Name: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	e.SetFile(sb.ID(), "/run/gha-phases", []byte("runner_start 2\n"))
	fr, ok := sb.(sandbox.FileReader)
	if !ok {
		t.Fatal("engine sandbox is no FileReader")
	}
	if got, err := fr.ReadFile(bg, "/run/gha-phases"); err != nil || string(got) != "runner_start 2\n" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := fr.ReadFile(bg, "/missing"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing file: %v", err)
	}
	e.SetLabel(sb.ID(), engine.LabelOwner, "someone")
	if _, err := fr.ReadFile(bg, "/run/gha-phases"); !errors.Is(err, sandbox.ErrForeign) {
		t.Fatalf("foreign: %v", err)
	}
	e.SetLabel(sb.ID(), engine.LabelOwner, "gha")
	if err := sb.Remove(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := fr.ReadFile(bg, "/run/gha-phases"); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("removed: %v", err)
	}
	p := newBackend(t, nil, func(c *engine.Config) { c.Engine = plainEngine{&sandboxtest.Engine{}} })
	sb2, err := p.Create(bg, sandbox.Spec{Owner: "gha", Name: "r2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sb2.(sandbox.FileReader).ReadFile(bg, "/x"); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("no file copy: %v", err)
	}
}
