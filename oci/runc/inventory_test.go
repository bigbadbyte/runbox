package runc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/inventory"
)

func TestInventoryAfterRestart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	running, err := e.b.Create(ctx, spec("run"))
	if err != nil {
		t.Fatal(err)
	}
	exited, err := e.b.Create(ctx, spec("exited"))
	if err != nil {
		t.Fatal(err)
	}
	// The init of "exited" ends on its own; the container still needs delete.
	if err := os.Remove(filepath.Join(exited.(*Container).Dir(), "state", "alive")); err != nil {
		t.Fatal(err)
	}
	provisioned, err := e.b.Provision(spec("prov"))
	if err != nil {
		t.Fatal(err)
	}

	b2, err := New(e.b.cfg)
	if err != nil {
		t.Fatal(err)
	}
	infos, err := b2.List(ctx, "o")
	if err != nil || len(infos) != 3 {
		t.Fatalf("%+v %v", infos, err)
	}
	state := map[string]bool{}
	for _, i := range infos {
		state[i.ID] = i.Running
	}
	if !state[running.ID()] || state[exited.ID()] || state[provisioned.ID()] {
		t.Fatalf("running flags: %v", state)
	}
	for _, sb := range []sandbox.Sandbox{running, exited, provisioned} {
		a, err := b2.Adopt(ctx, sb.ID(), "o")
		if err != nil {
			t.Fatal(err)
		}
		dir := a.(*Container).Dir()
		if err := a.Remove(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("bundle %s left: %v", dir, err)
		}
	}
	calls := e.calls(t)
	if !strings.Contains(calls, "delete --force t-run") || !strings.Contains(calls, "delete --force t-exited") {
		t.Fatalf("adopted started containers must be deleted:\n%s", calls)
	}
	if strings.Contains(calls, "delete --force t-prov") {
		t.Fatalf("a never-run container has nothing to delete:\n%s", calls)
	}
	if infos, _ := b2.List(ctx, "o"); len(infos) != 0 {
		t.Fatalf("still listed: %+v", infos)
	}
}

func TestInventoryOwnership(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sb, err := e.b.Create(ctx, spec("mine"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(ctx) })
	if infos, err := e.b.List(ctx, "someone-else"); err != nil || len(infos) != 0 {
		t.Fatalf("%+v %v", infos, err)
	}
	if _, err := e.b.Adopt(ctx, sb.ID(), "someone-else"); !errors.Is(err, sandbox.ErrForeign) {
		t.Fatalf("want ErrForeign, got %v", err)
	}
	for _, id := range []string{"", "..", "a/b", "t-none"} {
		if _, err := e.b.Adopt(ctx, id, "o"); !errors.Is(err, sandbox.ErrNotFound) {
			t.Errorf("Adopt(%q) = %v", id, err)
		}
	}
}

func TestInventorySkipsUnknownBundles(t *testing.T) {
	e := newEnv(t)
	for name, content := range map[string]string{
		"t-oci-a-1":   "",
		"t-oci-b-1":   "{",
		"t-oci-c-1":   `{"id":"t-other","owner":"o"}`,
		"elsewhere-1": `{"id":"elsewhere","owner":"o"}`,
	} {
		dir := filepath.Join(e.tmp, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			if err := os.WriteFile(filepath.Join(dir, ownerFile), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if infos, err := e.b.List(context.Background(), "o"); err != nil || len(infos) != 0 {
		t.Fatalf("%+v %v", infos, err)
	}
	e.b.cfg.TempDir = filepath.Join(e.tmp, "t-oci-a-1", "missing", "x")
	if infos, err := e.b.List(context.Background(), "o"); err != nil || infos != nil {
		t.Fatalf("missing temp dir: %+v %v", infos, err)
	}
	f := filepath.Join(e.tmp, "file")
	_ = os.WriteFile(f, nil, 0o600)
	e.b.cfg.TempDir = f
	if _, err := e.b.List(context.Background(), "o"); err == nil {
		t.Fatal("List over a file must fail")
	}
	if _, err := e.b.Adopt(context.Background(), "t-x", "o"); err == nil || errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("Adopt over a file: %v", err)
	}
}

func TestProvisionFailsWithoutOwnerRecord(t *testing.T) {
	e := newEnv(t)
	fakeMounts(t, func(_, dst, fstype string, _ uintptr) error {
		if fstype == "tmpfs" {
			// Make the bundle unwritable once it exists: the owner
			// record is the first file written into it.
			return os.Chmod(dst, 0o500)
		}
		return nil
	})
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if _, err := e.b.Provision(spec("x")); err == nil || !strings.Contains(err.Error(), "owner record") {
		t.Fatalf("want owner record error, got %v", err)
	}
}

// A container records the process holding it: not held for this process,
// held while another live process holds it, and Adopt takes it over.
func TestInventoryHeld(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sb, err := e.b.Create(ctx, spec("h"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(ctx) })
	held := func() bool {
		infos, err := e.b.List(ctx, "o")
		if err != nil || len(infos) != 1 {
			t.Fatalf("%+v %v", infos, err)
		}
		return infos[0].Held
	}
	if held() {
		t.Fatal("own container reported held by another")
	}
	path := filepath.Join(sb.(*Container).Dir(), ownerFile)
	r, err := inventory.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	r.PID, r.Start = os.Getppid(), 0 // live, start unknown: counts as held
	if err := inventory.Write(path, r); err != nil {
		t.Fatal(err)
	}
	if !held() {
		t.Fatal("container of another live process not reported held")
	}
	if _, err := e.b.Adopt(ctx, sb.ID(), "o"); err != nil {
		t.Fatal(err)
	}
	if held() {
		t.Fatal("Adopt must take the container over")
	}
	if os.Geteuid() == 0 {
		return // root writes read-only files
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.Adopt(ctx, sb.ID(), "o"); err == nil {
		t.Fatal("Adopt must fail when the claim can't be written")
	}
	_ = os.Chmod(path, 0o600)
}
