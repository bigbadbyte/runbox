package runc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/uidslots"
)

var testBlock = uidslots.Block{Owner: "wisp-sandbox", Base: 200000, Size: 1000, Slots: 4}

type chownCall struct {
	path     string
	uid, gid int
}

// slotEnv is newEnv with uid slots and recorded chown/chmod calls.
func slotEnv(t *testing.T) (*env, *[]chownCall) {
	t.Helper()
	e := newEnv(t)
	a, err := uidslots.New(testBlock, filepath.Join(t.TempDir(), "slots"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := e.b.cfg
	cfg.UIDSlots = a
	if e.b, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	var calls []chownCall
	oldChown, oldChmod := lchown, chmod
	lchown = func(p string, uid, gid int) error { calls = append(calls, chownCall{p, uid, gid}); return nil }
	chmod = func(p string, m os.FileMode) error { return os.Chmod(p, m) }
	t.Cleanup(func() { lchown, chmod = oldChown, oldChmod })
	return e, &calls
}

func TestUIDSlotsPerOwner(t *testing.T) {
	e, calls := slotEnv(t)
	if !e.b.Properties().Has(sandbox.PropTenantUIDIsolation) {
		t.Fatal("no tenant_uid_isolation")
	}
	data, ro := t.TempDir(), t.TempDir()
	s := sandbox.Spec{Owner: "acme", Name: "a", Mounts: []sandbox.Mount{{Source: data, Target: "/data"}, {Source: ro, Target: "/ref", ReadOnly: true}}}
	ca, err := e.b.Provision(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ca.Remove(context.Background()) })
	cb, err := e.b.Provision(sandbox.Spec{Owner: "beta", Name: "b"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cb.Remove(context.Background()) })
	ma, mb := ca.spec.UIDMap, cb.spec.UIDMap
	if len(ma) != 1 || ma[0].HostID != 200000 || len(mb) != 1 || mb[0].HostID != 201000 || ca.spec.GIDMap[0] != ma[0] {
		t.Fatalf("maps %+v %+v", ma, mb)
	}
	if len(*calls) != 1 || (*calls)[0] != (chownCall{data, 200000, 200000}) {
		t.Fatalf("chown calls %+v (read-only mount must be left alone)", *calls)
	}
	if fi, _ := os.Stat(data); fi.Mode().Perm() != 0o700 {
		t.Fatalf("data mode %v", fi.Mode())
	}
}

// A spec may carry its owner's map, never another one.
func TestUIDSlotsExplicitMap(t *testing.T) {
	e, _ := slotEnv(t)
	ra, _ := e.b.cfg.UIDSlots.Claim("acme")
	rb, _ := e.b.cfg.UIDSlots.Claim("beta")
	c, err := e.b.Provision(sandbox.Spec{Owner: "acme", Name: "a2", UIDMap: ra.Mappings(), GIDMap: ra.Mappings()})
	if err != nil {
		t.Fatal("same owner, its own map:", err)
	}
	t.Cleanup(func() { _ = c.Remove(context.Background()) })
	if _, err := e.b.Provision(sandbox.Spec{Owner: "acme", Name: "a3", UIDMap: rb.Mappings()}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("another owner's map accepted: %v", err)
	}
}

// A source owned by another slot of the block is another tenant's data and
// is refused; one owned by the own slot or by a uid outside the block is
// taken over. The block is placed around the test user's uid.
func TestUIDSlotsRefuseForeignData(t *testing.T) {
	uid := uint32(os.Getuid())
	if uid < 1000 {
		t.Skip("needs an ordinary test user")
	}
	old := lchown
	t.Cleanup(func() { lchown = old })
	lchown = func(string, int, int) error { return nil }
	dir := t.TempDir()
	blk := uidslots.Block{Owner: "o", Base: uid - uid%1000, Size: 1000, Slots: 4}
	if err := giveTo(dir, uidslots.Range{Base: blk.Base + 1000, Size: 1000}, blk); !errors.Is(err, sandbox.ErrForeign) {
		t.Fatalf("foreign data: %v", err)
	}
	if err := giveTo(dir, uidslots.Range{Base: blk.Base, Size: 1000}, blk); err != nil {
		t.Fatalf("own data: %v", err)
	}
	if err := giveTo(dir, uidslots.Range{Base: 200000, Size: 1000}, testBlock); err != nil {
		t.Fatalf("outside the block: %v", err)
	}
}

func TestUIDSlotsErrors(t *testing.T) {
	e, _ := slotEnv(t)
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{"missing": "/nonexistent-src", "file": file} {
		_, err := e.b.Provision(sandbox.Spec{Owner: "o", Name: name, Mounts: []sandbox.Mount{{Source: src, Target: "/data"}}})
		if !errors.Is(err, sandbox.ErrInvalidSpec) {
			t.Errorf("%s source: %v", name, err)
		}
	}
	lchown = func(string, int, int) error { return errors.New("eperm") }
	dir := t.TempDir()
	if _, err := e.b.Provision(sandbox.Spec{Owner: "o", Name: "c", Mounts: []sandbox.Mount{{Source: dir, Target: "/data"}}}); err == nil ||
		!strings.Contains(err.Error(), "chown") {
		t.Errorf("chown failure: %v", err)
	}
	lchown = func(string, int, int) error { return nil }
	chmod = func(string, os.FileMode) error { return errors.New("eperm") }
	if _, err := e.b.Provision(sandbox.Spec{Owner: "o", Name: "m", Mounts: []sandbox.Mount{{Source: dir, Target: "/data"}}}); err == nil ||
		!strings.Contains(err.Error(), "chmod") {
		t.Errorf("chmod failure: %v", err)
	}
	if _, err := e.b.Provision(sandbox.Spec{Owner: "a\nb", Name: "x"}); err == nil {
		t.Error("bad owner claimed a slot")
	}
}

func TestUIDSlotsPreflight(t *testing.T) {
	e, _ := slotEnv(t)
	oldEUID, oldLook := euid, lookPath
	t.Cleanup(func() { euid, lookPath = oldEUID, oldLook })
	euid = func() int { return 0 }
	lookPath = func(string) (string, error) { return "/bin/runc", nil }
	if err := e.b.Preflight(context.Background()); err == nil || !strings.Contains(err.Error(), "subuid") {
		t.Fatalf("missing reservation: %v", err)
	}
}

// SlotKey splits one owner's sandboxes into tenants with their own slots.
func TestUIDSlotsSlotKey(t *testing.T) {
	e, _ := slotEnv(t)
	cfg := e.b.cfg
	cfg.SlotKey = func(s sandbox.Spec) string { return s.Owner + "/" + s.Name }
	b, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var maps [][]sandbox.IDMapping
	for _, name := range []string{"t1", "t2"} {
		c, err := b.Provision(sandbox.Spec{Owner: "wisp", Name: name})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Remove(context.Background()) })
		maps = append(maps, c.spec.UIDMap)
	}
	if maps[0][0].HostID == maps[1][0].HostID {
		t.Fatalf("same owner, different tenants share a slot: %+v", maps)
	}
	if r, ok := cfg.UIDSlots.Lookup("wisp/t2"); !ok || r.Base != maps[1][0].HostID {
		t.Fatalf("slot not claimed under the key: %+v %v", r, ok)
	}
}
