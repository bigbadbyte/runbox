package uidslots

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

var small = Block{Owner: "wisp-sandbox", Base: 0x71000000, Size: 1000, Slots: 3}

func newAlloc(t *testing.T, b Block) *Allocator {
	t.Helper()
	a, err := New(b, filepath.Join(t.TempDir(), "slots"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestClaimDistinctPersistentReleased(t *testing.T) {
	a := newAlloc(t, small)
	ra, err := a.Claim("tenant-a")
	if err != nil || ra != (Range{Base: 0x71000000, Size: 1000}) {
		t.Fatalf("a: %+v %v", ra, err)
	}
	rb, _ := a.Claim("tenant-b")
	if rb.Base != ra.Base+1000 || rb.Contains(ra.Base) || !rb.Contains(rb.Base+999) || rb.Contains(rb.Base+1000) {
		t.Fatalf("b: %+v", rb)
	}
	m := rb.Mappings()
	if len(m) != 1 || m[0] != (sandbox.IDMapping{ContainerID: 0, HostID: rb.Base, Size: 1000}) {
		t.Fatalf("mappings %+v", m)
	}
}

func TestClaimSurvivesRestartAndRelease(t *testing.T) {
	a := newAlloc(t, small)
	ra, _ := a.Claim("tenant-a")
	rb, _ := a.Claim("tenant-b")
	again, _ := New(small, a.dir, a.subidDir) // a restart
	if r, _ := again.Claim("tenant-a"); r != ra {
		t.Fatalf("after restart a got %+v", r)
	}
	if r, ok := again.Lookup("tenant-b"); !ok || r != rb {
		t.Fatalf("lookup %+v %v", r, ok)
	}
	if _, ok := again.Lookup("nobody"); ok {
		t.Fatal("lookup of an unclaimed owner")
	}
	for i := 0; i < 2; i++ {
		if err := again.Release("tenant-a"); err != nil {
			t.Fatal("release", i, err)
		}
	}
	if r, _ := again.Claim("tenant-c"); r != ra {
		t.Fatalf("freed slot not reused: %+v", r)
	}
}

func TestExhaustedAndBadOwner(t *testing.T) {
	a := newAlloc(t, small)
	for i := 0; i < small.Slots; i++ {
		if _, err := a.Claim(fmt.Sprint("t", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Claim("one-too-many"); err == nil || !strings.Contains(err.Error(), "all 3") {
		t.Fatalf("exhausted: %v", err)
	}
	for _, bad := range []string{"", "a\nb", "a\x00"} {
		if _, err := a.Claim(bad); !errors.Is(err, sandbox.ErrInvalidSpec) {
			t.Errorf("owner %q: %v", bad, err)
		}
	}
}

// Concurrent claims (as from several processes) never share a range.
func TestConcurrentClaims(t *testing.T) {
	b := small
	b.Slots = 20
	a := newAlloc(t, b)
	var mu sync.Mutex
	seen := map[uint32]string{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(owner string) {
			defer wg.Done()
			other, _ := New(b, a.dir, a.subidDir)
			r, err := other.Claim(owner)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || seen[r.Base] != "" {
				t.Errorf("%s: %+v %v (also %s)", owner, r, err, seen[r.Base])
			}
			seen[r.Base] = owner
		}(fmt.Sprint("t", i))
	}
	wg.Wait()
}

func TestBlockValidate(t *testing.T) {
	if err := DefaultBlock.Validate(); err != nil {
		t.Fatal(err)
	}
	if DefaultBlock.Line() != "wisp-sandbox:1895825408:4194304" {
		t.Fatal(DefaultBlock.Line())
	}
	gha := Block{Base: 0x70000000, Size: 65536, Slots: 64}
	if DefaultBlock.Base < uint32(gha.end()) || DefaultBlock.Base < 165536+65536 {
		t.Fatal("default block overlaps gha-scaleset or sysbox")
	}
	for _, bad := range []Block{
		{Owner: "", Base: 1 << 20, Size: 1, Slots: 1}, {Owner: "a:b", Base: 1 << 20, Size: 1, Slots: 1},
		{Owner: "o", Base: 1 << 20, Size: 0, Slots: 1}, {Owner: "o", Base: 1 << 20, Size: 1, Slots: 0},
		{Owner: "o", Base: 0x7fff0000, Size: 65536, Slots: 2},
	} {
		if _, err := New(bad, "/tmp/x", ""); !errors.Is(err, sandbox.ErrInvalidSpec) {
			t.Errorf("%+v accepted", bad)
		}
	}
	if _, err := New(small, "rel", ""); err == nil {
		t.Error("relative dir accepted")
	}
	if a, _ := New(small, "/x/../y", ""); a.subidDir != "/etc" || a.dir != "/y" || a.Block() != small {
		t.Errorf("defaults %+v", a)
	}
}

func TestStorageErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a, _ := New(small, filepath.Join(file, "slots"), "")
	if _, err := a.Claim("o"); err == nil {
		t.Error("claim under a file")
	}
	if err := a.Release("o"); err == nil {
		t.Error("release under a file")
	}
	a = newAlloc(t, small)
	if err := os.MkdirAll(filepath.Join(a.dir, ".lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Claim("o"); err == nil {
		t.Error("lock file is a directory")
	}
	a = newAlloc(t, small)
	if err := os.MkdirAll(filepath.Join(a.dir, "0"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(a.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a.dir, 0o700) })
	if _, err := a.Claim("o"); err == nil && os.Geteuid() != 0 {
		t.Error("claim in a read-only dir")
	}
}

func TestWriteFailureRemovesClaim(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full")
	}
	a := newAlloc(t, small)
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(a.dir, "missing"), a.slotFile(0)); err != nil {
		t.Fatal(err)
	}
	// O_EXCL refuses even a dangling symlink: slot 0 counts as taken.
	if r, err := a.Claim("o"); err != nil || r.Base != small.Base+small.Size {
		t.Fatalf("%+v %v", r, err)
	}
	old := openFile
	t.Cleanup(func() { openFile = old })
	openFile = func(string, int, os.FileMode) (*os.File, error) { return os.OpenFile("/dev/full", os.O_WRONLY, 0) }
	if _, err := a.Claim("p"); err == nil {
		t.Fatal("write to /dev/full succeeded")
	}
	if _, err := os.Lstat(a.slotFile(2)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed claim left its file")
	}
}

// Prune frees the slots of gone owners (and empty claims) only.
func TestPrune(t *testing.T) {
	a := newAlloc(t, small)
	for _, o := range []string{"live", "dead"} {
		if _, err := a.Claim(o); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(a.slotFile(2), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Prune(func(o string) bool { return o == "dead" }); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Lookup("live"); !ok {
		t.Fatal("live owner pruned")
	}
	if r, err := a.Claim("new"); err != nil || r.Base != small.Base+small.Size {
		t.Fatalf("dead slot not reused: %+v %v", r, err)
	}
	if r, err := a.Claim("new2"); err != nil || r.Base != small.Base+2*small.Size {
		t.Fatalf("empty slot not reused: %+v %v", r, err)
	}
	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	b, _ := New(small, filepath.Join(file, "slots"), "")
	if err := b.Prune(func(string) bool { return true }); err == nil {
		t.Error("prune under a file")
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(a.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a.dir, 0o700) })
	if err := a.Prune(func(string) bool { return true }); err == nil {
		t.Error("prune in a read-only dir")
	}
}
