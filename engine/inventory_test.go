package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// managed returns the labels the driver puts on owner's container name.
func managed(owner, name, holder string) map[string]string {
	return map[string]string{
		engine.LabelManaged: "true", engine.LabelOwner: owner, engine.LabelName: name,
		engine.LabelBackend: "sysbox", engine.LabelHolder: holder,
	}
}

// The daemon is shared: containers of gha-scaleset, of another backend, or
// with forged labels are never listed, adopted, stopped or removed.
func TestForeignContainersUntouched(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	e.Put("gha-runner-1", map[string]string{"io.bbb.gha-scaleset.managed": "true"}, true)
	kata := managed("o", "k", "")
	kata[engine.LabelBackend] = "kata"
	e.Put("sandbox-o.k", kata, true)
	e.Put("impostor", managed("o", "x", ""), true) // labels say o/x, name doesn't match
	infos, err := b.List(bg, "o")
	if err != nil || len(infos) != 0 {
		t.Fatalf("foreign containers listed: %+v %v", infos, err)
	}
	for _, id := range []string{"gha-runner-1", "sandbox-o.k", "impostor"} {
		if _, err := b.Adopt(bg, id, "o"); !errors.Is(err, sandbox.ErrForeign) {
			t.Errorf("Adopt(%s): %v", id, err)
		}
	}
	for _, id := range []string{"", "..", "a/b"} {
		if _, err := b.Adopt(bg, id, "o"); !errors.Is(err, sandbox.ErrNotFound) {
			t.Errorf("Adopt(%q): %v", id, err)
		}
	}
	if len(e.Runs()) != 0 {
		t.Fatal("nothing may be created")
	}
}

// A handle whose container was replaced by a foreign one (same name) must
// neither stop nor remove it.
func TestStopRemoveRefuseReplacedContainer(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	sb, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	e.SetLabel(sb.ID(), engine.LabelOwner, "someone-else")
	if err := sb.Stop(bg, 0); !errors.Is(err, sandbox.ErrForeign) {
		t.Fatalf("Stop: %v", err)
	}
	if err := sb.Remove(bg); !errors.Is(err, sandbox.ErrForeign) {
		t.Fatalf("Remove: %v", err)
	}
	if st, err := e.Inspect(bg, sb.ID()); err != nil || !st.Running {
		t.Fatalf("foreign container touched: %+v %v", st, err)
	}
}

func TestHeld(t *testing.T) {
	e := &sandboxtest.Engine{}
	dir := filepath.Join(t.TempDir(), "state")
	b := newBackend(t, e, func(c *engine.Config) { c.StateDir = dir })
	mine, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "mine", Labels: map[string]string{"team": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	e.Put("sandbox-o.parent", managed("o", "parent", "1/0/pid:[other]"), true) // another PID namespace: held
	e.Put("sandbox-o.gone", managed("o", "gone", "999999999/1/"+selfNS(t)), false)
	e.Put("sandbox-o.junk", managed("o", "junk", "garbage"), true)
	e.Put("sandbox-o.badnum", managed("o", "badnum", "x/y/z"), true)
	held := listHeld(t, b)
	want := map[string]bool{mine.ID(): false, "sandbox-o.parent": true, "sandbox-o.gone": false, "sandbox-o.junk": true, "sandbox-o.badnum": true}
	for id, w := range want {
		if held[id] != w {
			t.Errorf("%s: Held = %v, want %v", id, held[id], w)
		}
	}
	infos, _ := b.List(bg, "o")
	for _, i := range infos {
		if i.ID == mine.ID() && (i.Labels["team"] != "x" || !i.Running || i.Name != "mine") {
			t.Errorf("info: %+v", i)
		}
	}
	checkAdoptTakesOver(t, e, b, dir)
}

// Adopting takes a container over, seen by a fresh backend too (claim file
// on disk); Remove deletes the claim.
func checkAdoptTakesOver(t *testing.T, e *sandboxtest.Engine, b *engine.Backend, dir string) {
	t.Helper()
	if _, err := b.Adopt(bg, "sandbox-o.parent", "o"); err != nil {
		t.Fatal(err)
	}
	b2 := newBackend(t, e, func(c *engine.Config) { c.StateDir = dir })
	if listHeld(t, b2)["sandbox-o.parent"] {
		t.Fatal("adopted container still held by its creator")
	}
	gone, err := b2.Adopt(bg, "sandbox-o.gone", "o")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gone.Exec(bg, sandbox.ProcessSpec{Args: []string{"true"}}); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatalf("exec in a stopped adopted container: %v", err)
	}
	if err := gone.Remove(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sandbox-o.gone.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claim file left: %v", err)
	}
}

func TestAdoptErrors(t *testing.T) {
	e := &sandboxtest.Engine{}
	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	b := newBackend(t, e, func(c *engine.Config) { c.StateDir = filepath.Join(file, "state") })
	if _, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Adopt(bg, "sandbox-o.n", "o"); err == nil || !strings.Contains(err.Error(), "claim") {
		t.Fatalf("unwritable state dir: %v", err)
	}
	e.Errs = map[string]error{"inspect": errors.New("timeout"), "list": errors.New("down")}
	if _, err := b.Adopt(bg, "sandbox-o.n", "o"); err == nil || errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("inspect failure: %v", err)
	}
	if _, err := b.List(bg, "o"); err == nil || !strings.Contains(err.Error(), "down") {
		t.Fatalf("list failure: %v", err)
	}
}

func TestStopRemoveWait(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	sb, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Millisecond)
	defer cancel()
	if _, err := sb.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait on a running container: %v", err)
	}
	if err := sb.Stop(bg, time.Second); err != nil {
		t.Fatal(err)
	}
	if st, err := sb.Wait(bg); err != nil || st.Code != 137 {
		t.Fatalf("Wait: %+v %v", st, err)
	}
	if _, err := sb.Exec(bg, sandbox.ProcessSpec{Args: []string{"true"}}); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatalf("Exec after Stop: %v", err)
	}
	if err := sb.Remove(bg); err != nil {
		t.Fatal(err)
	}
	if err := sb.Stop(bg, 0); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("Stop after Remove: %v", err)
	}
	if st, err := sb.Wait(bg); err != nil || st.Code != -1 {
		t.Fatalf("Wait on a removed container: %+v %v", st, err)
	}
	if _, err := e.Inspect(bg, sb.ID()); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("container left: %v", err)
	}
}

// A container removed behind the driver's back: Stop and Remove succeed.
func TestVanishedContainer(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	sb1, _ := b.Create(bg, sandbox.Spec{Owner: "o", Name: "a"})
	sb2, _ := b.Create(bg, sandbox.Spec{Owner: "o", Name: "b"})
	_ = e.Remove(bg, sb1.ID())
	_ = e.Remove(bg, sb2.ID())
	if err := sb1.Stop(bg, 0); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := sb2.Remove(bg); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

func TestEngineErrors(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	sb, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	e.Errs = map[string]error{"stop": errors.New("stop-fail"), "remove": errors.New("rm-fail"), "wait": errors.New("wait-fail")}
	if err := sb.Stop(bg, 0); err == nil || !strings.Contains(err.Error(), "stop-fail") {
		t.Errorf("stop: %v", err)
	}
	if err := sb.Remove(bg); err == nil || !strings.Contains(err.Error(), "rm-fail") {
		t.Errorf("remove: %v", err)
	}
	if _, err := sb.Wait(bg); err == nil {
		t.Fatal("wait error swallowed")
	}
	e.Errs = map[string]error{"inspect": errors.New("timeout")}
	if err := sb.Stop(bg, 0); err == nil || errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("inspect failure on Stop: %v", err)
	}
	if err := sb.Remove(bg); err == nil {
		t.Fatal("inspect failure on Remove must not remove blindly")
	}
}

func TestExec(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	sb, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Exec(bg, sandbox.ProcessSpec{}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("no args: %v", err)
	}
	if _, err := sb.Exec(bg, sandbox.ProcessSpec{Args: []string{"true"}, Files: map[string]string{"/a": "b"}}); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("files: %v", err)
	}
	p, err := sb.Exec(bg, sandbox.ProcessSpec{Args: []string{"true"}}) // nil writers: discarded
	if err != nil {
		t.Fatal(err)
	}
	if st, err := p.Wait(bg); err != nil || st.Code != 0 {
		t.Fatalf("%+v %v", st, err)
	}
}

func selfNS(t *testing.T) string {
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		t.Skip("no /proc/self/ns/pid")
	}
	return ns
}

func listHeld(t *testing.T, b sandbox.Inventory) map[string]bool {
	t.Helper()
	infos, err := b.List(bg, "o")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, i := range infos {
		out[i.ID] = i.Held
	}
	return out
}
