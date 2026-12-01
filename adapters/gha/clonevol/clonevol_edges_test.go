package clonevol

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/testutil"
)

// faultyFake: the fake with per-slot failures (keyed by the path's base
// name) and a Renamer, so slot moves go through the backend.
type faultyFake struct {
	*testutil.FakeClone
	del     map[string]error
	ren     map[string]error
	renamed []string
}

func newFaulty() *faultyFake {
	return &faultyFake{FakeClone: testutil.NewFakeClone(), del: map[string]error{}, ren: map[string]error{}}
}

func (f *faultyFake) Delete(p string) error {
	if e := f.del[filepath.Base(p)]; e != nil {
		return e
	}
	return f.FakeClone.Delete(p)
}

func (f *faultyFake) Rename(from, to string) error {
	if e := f.ren[filepath.Base(from)]; e != nil {
		return e
	}
	f.renamed = append(f.renamed, filepath.Base(from)+">"+filepath.Base(to))
	return os.Rename(from, to)
}

func openWith(t *testing.T, be Backend, dir string, mut func(*Options)) *Pool {
	t.Helper()
	o := Options{Dir: dir, Interval: time.Minute}
	if mut != nil {
		mut(&o)
	}
	p, err := Open(be, o)
	mustDo(t, err)
	return p
}

// promoted: a pool with a staged latest (from runner r1).
func promoted(t *testing.T, be Backend) *Pool {
	t.Helper()
	p := openWith(t, be, t.TempDir(), nil)
	c, err := p.Clone(context.Background(), "r1")
	mustDo(t, err)
	put(t, filepath.Join(c, "f"), "1234")
	mustDo(t, errOf(p.Promote(context.Background(), "r1")))
	return p
}

// Slot moves use the backend's Renamer; a failing delete or rename of a
// slot fails Swap and Rollback.
func TestSwapRollbackErrors(t *testing.T) {
	boom := errors.New("boom")
	be := newFaulty()
	p := promoted(t, be)
	be.ren["latest"] = boom
	if ok, err := p.Swap(); ok || !errors.Is(err, boom) {
		t.Fatalf("rename latest: %v %v", ok, err)
	}
	delete(be.ren, "latest")
	mustDo(t, errOf2(p.Swap()))
	if strings.Join(be.renamed, ",") != "latest.new.r1>latest,latest>active" {
		t.Fatalf("renames through the backend: %v", be.renamed)
	}
	mustDo(t, errOf(p.Promote(context.Background(), "r1")))
	p.lastSwap = time.Time{}
	be.ren["active"] = boom
	if _, err := p.Swap(); !errors.Is(err, boom) {
		t.Fatalf("rename active: %v", err)
	}
	delete(be.ren, "active")
	mustDo(t, errOf2(p.Swap()))
	mustDo(t, errOf(p.Promote(context.Background(), "r1")))
	p.lastSwap = time.Time{}
	be.del["previous"] = boom
	if _, err := p.Swap(); !errors.Is(err, boom) {
		t.Fatalf("delete previous: %v", err)
	}
	be.del["active"] = boom
	if err := p.Rollback(); !errors.Is(err, boom) {
		t.Fatalf("delete active: %v", err)
	}
	delete(be.del, "active")
	be.ren["previous"] = boom
	if err := p.Rollback(); !errors.Is(err, boom) {
		t.Fatalf("rename previous: %v", err)
	}
	delete(be.ren, "previous")
	p.previousSize = -1
	mustDo(t, p.Rollback())
	if p.activeSize != 4 {
		t.Fatalf("an unknown size is measured on rollback: %d", p.activeSize)
	}
}

func errOf2(_ bool, err error) error { return err }

// stage: a latest that can't be replaced, or a frozen copy that can't be
// moved, fails the promotion.
func TestStageErrors(t *testing.T) {
	boom := errors.New("boom")
	be := newFaulty()
	p := promoted(t, be)
	be.del["latest"] = boom
	if r, err := p.Promote(context.Background(), "r1"); r != "failed" || !errors.Is(err, boom) {
		t.Fatalf("delete latest: %s %v", r, err)
	}
	if exists(p.path("latest.new.r1")) {
		t.Fatal("the frozen copy is dropped")
	}
	delete(be.del, "latest")
	be.ren["latest.new.r1"] = boom
	if r, err := p.Promote(context.Background(), "r1"); r != "failed" || !errors.Is(err, boom) {
		t.Fatalf("rename: %s %v", r, err)
	}
}

// badFreeze: a copying backend whose copy fails.
type badFreeze struct{ *testutil.FakeClone }

func (badFreeze) Freeze(string, string) error { return errors.New("send failed") }

func TestPromoteErrors(t *testing.T) {
	be := testutil.NewFakeClone()
	p := openWith(t, be, t.TempDir(), nil)
	ctx := context.Background()
	_, _ = p.Clone(ctx, "r1")
	be.Fail["Total"] = errors.New("du failed")
	if r, err := p.Promote(ctx, "r1"); r != "failed" || err == nil {
		t.Fatalf("size failure: %s %v", r, err)
	}
	fz := badFreeze{testutil.NewFakeClone()}
	p2 := openWith(t, fz, t.TempDir(), nil)
	_, _ = p2.Clone(ctx, "r1")
	if r, err := p2.Promote(ctx, "r1"); r != "failed" || err == nil || exists(p2.path("latest.new.r1")) {
		t.Fatalf("freeze failure: %s %v", r, err)
	}
}

// Open: a refused dir, an unusable layout, leftovers of interrupted
// promotions, an existing latest, unmeasurable slots.
func TestOpenEdges(t *testing.T) {
	be := testutil.NewFakeClone()
	f := filepath.Join(t.TempDir(), "file")
	put(t, f, "x")
	if _, err := Open(checkFails{be}, Options{Dir: t.TempDir()}); err == nil {
		t.Fatal("a failed Check fails Open")
	}
	dir := t.TempDir()
	put(t, filepath.Join(dir, "clones"), "not a dir")
	if _, err := Open(be, Options{Dir: dir}); err == nil {
		t.Fatal("clones must be a directory")
	}
	dir = t.TempDir()
	put(t, filepath.Join(dir, "latest.new.r9", "x"), "half")
	put(t, filepath.Join(dir, "stage", "r9", "x"), "half")
	put(t, filepath.Join(dir, "latest", "x"), "123")
	put(t, filepath.Join(dir, "active", "x"), "12")
	p := openWith(t, be, dir, nil)
	if exists(p.path("latest.new.r9")) || exists(p.path("stage", "r9")) {
		t.Fatal("unfinished promotions are dropped")
	}
	if p.latestSize != 3 || p.activeSize != 2 {
		t.Fatalf("sizes %d %d", p.latestSize, p.activeSize)
	}
	be.Fail["Total"] = errors.New("du failed")
	p2 := openWith(t, be, dir, nil)
	if p2.latestSize != -1 || p2.activeSize != -1 {
		t.Fatal("unmeasurable slots are unknown")
	}
}

type checkFails struct{ *testutil.FakeClone }

func (checkFails) Check(string) error { return errors.New("not cow") }

// refLimit: a backend that caps referenced bytes itself.
type refLimit struct{ *testutil.FakeClone }

func (refLimit) CapsReferenced() bool { return true }

// limit: an unknown base size refuses the clone; a base above the limit
// leaves a minimal margin; a referenced-bytes backend gets the full size.
func TestCloneLimitEdges(t *testing.T) {
	ctx := context.Background()
	be := testutil.NewFakeClone()
	dir := t.TempDir()
	put(t, filepath.Join(dir, "active", "x"), "12345")
	be.Fail["Total"] = errors.New("du failed")
	p := openWith(t, be, dir, func(o *Options) { o.MaxRunner = 1 << 30 })
	if _, err := p.Clone(ctx, "r1"); err == nil || !strings.Contains(err.Error(), "base size unknown") {
		t.Fatalf("unknown base: %v", err)
	}
	delete(be.Fail, "Total")
	p2 := openWith(t, be, dir, func(o *Options) { o.MaxRunner = 3 })
	c, err := p2.Clone(ctx, "r2")
	if err != nil || be.Limits[c] != 1<<20 {
		t.Fatalf("minimal margin: %d %v", be.Limits[c], err)
	}
	rl := refLimit{testutil.NewFakeClone()}
	p3 := openWith(t, rl, dir, func(o *Options) { o.MaxRunner = 7 })
	c3, err := p3.Clone(ctx, "r3")
	if err != nil || rl.Limits[c3] != 7 {
		t.Fatalf("referenced cap: %d %v", rl.Limits[c3], err)
	}
}

// noSizer hides the fake's Sizer: the pool layer falls back to statfs.
type noSizer struct{ Backend }

type freeFails struct{ *testutil.FakeClone }

func (freeFails) Free(string) (int64, error) { return 0, errors.New("no free") }

func TestPoolLayerAndHost(t *testing.T) {
	dir := t.TempDir()
	size, free, err := PoolLayer(noSizer{testutil.NewFakeClone()}, dir).Stat()
	if err != nil || size <= 0 || free != 1<<40 {
		t.Fatalf("statfs size: %d %d %v", size, free, err)
	}
	if _, _, err := PoolLayer(freeFails{testutil.NewFakeClone()}, dir).Stat(); err == nil {
		t.Fatal("free failure surfaces")
	}
	h := HostLayer(dir)
	if s, f, err := h.Stat(); h.Name != "host" || err != nil || s <= 0 || f <= 0 {
		t.Fatalf("host layer: %d %d %v", s, f, err)
	}
	if _, _, err := StatFS(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("statfs of a missing path")
	}
}

func TestPoolPathsAndRunners(t *testing.T) {
	p := openWith(t, testutil.NewFakeClone(), t.TempDir(), nil)
	if p.ClonePath("r1") != filepath.Join(p.o.Dir, "clones", "r1") {
		t.Fatal(p.ClonePath("r1"))
	}
	mustDo(t, os.RemoveAll(p.path("clones")))
	if _, err := p.Runners(); err == nil {
		t.Fatal("unreadable clones dir")
	}
}

func TestDeletePathsErrors(t *testing.T) {
	mustDo(t, deletePaths("/nonexistent", nil))
	re := []*regexp.Regexp{regexp.MustCompile(`^(?:ro/x)$`)}
	if err := deletePaths(filepath.Join(t.TempDir(), "missing"), re); err == nil {
		t.Fatal("a missing root fails the walk")
	}
	root := t.TempDir()
	put(t, filepath.Join(root, "ro", "x"), "x")
	mustDo(t, os.Chmod(filepath.Join(root, "ro"), 0o555))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "ro"), 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err := deletePaths(root, re); err == nil {
		t.Fatal("a failed removal surfaces")
	}
}

// Steps: files validation, owner on a missing root and on special files.
func TestStepEdges(t *testing.T) {
	if e := validateFiles(StepSpec{Delete: []string{"("}}); len(e) != 1 {
		t.Fatalf("bad delete pattern: %v", e)
	}
	if e := validateFiles(StepSpec{Delete: []string{"tmp/.*"}}); e != nil {
		t.Fatalf("valid: %v", e)
	}
	if e := validateOwner(StepSpec{UID: 1, GID: 1}); e != nil {
		t.Fatalf("valid owner: %v", e)
	}
	var got []string
	lchown = func(path string, _, _ int) error { got = append(got, filepath.Base(path)); return nil }
	t.Cleanup(func() { lchown = os.Lchown })
	st, err := NewStep(StepSpec{Type: "owner"})
	mustDo(t, err)
	if err := st.Apply(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing root fails")
	}
	root := t.TempDir()
	put(t, filepath.Join(root, "f"), "x")
	mustDo(t, syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600))
	mustDo(t, st.Apply(root))
	if strings.Join(got, ",") != filepath.Base(root)+",f" {
		t.Fatalf("fifos are left alone: %v", got)
	}
}
