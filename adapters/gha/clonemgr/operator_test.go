package clonemgr

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
	"github.com/bigbadbyte/runbox/adapters/gha/testutil"
)

func fakeOpts(be clonevol.Backend) Options {
	return Options{Backend: func(string) (clonevol.Backend, error) { return be, nil }}
}

func TestRollback(t *testing.T) {
	uri := t.TempDir()
	c := cfgWith(t, uri, "data")
	be := testutil.NewFakeClone()
	var out bytes.Buffer
	if err := Rollback(c, "nosuch", fakeOpts(be), &out); err == nil {
		t.Fatal("unknown volume accepted")
	}
	if err := Rollback(c, "data", fakeOpts(be), &out); err == nil || !strings.Contains(err.Error(), "previous") {
		t.Fatalf("no previous: %v", err)
	}
	for _, d := range []string{"active", "previous"} {
		if err := be.Snapshot("", filepath.Join(uri, d), false); err != nil {
			t.Fatal(err)
		}
	}
	if err := Rollback(c, "data", fakeOpts(be), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "active again") {
		t.Fatalf("out = %s", out.String())
	}
	bad := Options{Backend: func(string) (clonevol.Backend, error) { return nil, errors.New("nope") }}
	if err := Rollback(c, "data", bad, &out); err == nil {
		t.Fatal("backend error ignored")
	}
}

func TestCheck(t *testing.T) {
	uri := t.TempDir()
	c := cfgWith(t, uri, "data")
	if err := Check(c, fakeOpts(testutil.NewFakeClone())); err != nil {
		t.Fatal(err)
	}
	be := testutil.NewFakeClone()
	be.SetFree(1 << 20)
	var b bytes.Buffer
	o := fakeOpts(be)
	o.Log = slog.New(slog.NewTextHandler(&b, nil))
	if err := Check(c, o); err != nil || !strings.Contains(b.String(), "reserve") {
		t.Fatalf("low space: %v %s", err, b.String())
	}
	bad := Options{Backend: func(string) (clonevol.Backend, error) { return nil, errors.New("nope") }}
	if err := Check(c, bad); err == nil || !strings.Contains(err.Error(), "volumes.data.source.clone") {
		t.Fatalf("backend: %v", err)
	}
	c.Volumes["data"].Source.Clone.URI = filepath.Join(uri, "missing")
	if err := Check(c, fakeOpts(be)); err == nil || !strings.Contains(err.Error(), "existing directory") {
		t.Fatalf("missing uri: %v", err)
	}
	c.Volumes["data"].Source.Clone.Image.Size = "1GiB"
	if err := Check(c, fakeOpts(be)); err == nil || !strings.Contains(err.Error(), "source.clone.image is set") {
		t.Fatalf("managed hint: %v", err)
	}
}

type refusingBackend struct{ *testutil.FakeClone }

func (refusingBackend) Check(string) error { return errors.New("not btrfs") }

func TestCheckBackendRefuses(t *testing.T) {
	c := cfgWith(t, t.TempDir(), "data")
	if err := Check(c, fakeOpts(refusingBackend{testutil.NewFakeClone()})); err == nil || !strings.Contains(err.Error(), "not btrfs") {
		t.Fatalf("err = %v", err)
	}
}

type refPool struct{ err error }

func (r refPool) RunRef(context.Context, string, string, string) (ci.RunRef, error) {
	return ci.RunRef{}, nil
}
func (r refPool) CheckRefAccess(_ context.Context, owner, repo string) error {
	if owner != "o" || repo != "r.x" {
		return errors.New("wrong repo " + owner + "/" + repo)
	}
	return r.err
}

func TestCheckRefRules(t *testing.T) {
	c := cfgWith(t, t.TempDir(), "data")
	log := slog.New(slog.DiscardHandler)
	if err := CheckRefRules(context.Background(), c, nil, log); err != nil {
		t.Fatalf("no ref rules: %v", err)
	}
	cs := c.Volumes["data"].Source.Clone
	cs.Refresh.When = append(cs.Refresh.When, config.RefreshRule{Repo: `o/r\.x`, Refs: []string{"refs/heads/main"}})
	if err := CheckRefRules(context.Background(), c, struct{}{}, log); err == nil || !strings.Contains(err.Error(), "when[1]") {
		t.Fatalf("no ref facts: %v", err)
	}
	if err := CheckRefRules(context.Background(), c, refPool{}, log); err != nil {
		t.Fatal(err)
	}
	if err := CheckRefRules(context.Background(), c, refPool{err: errors.New("needs actions:read")}, log); err == nil ||
		!strings.Contains(err.Error(), "actions:read") {
		t.Fatalf("access: %v", err)
	}
	cs.Refresh.When[1].Repo = "o/.*"
	var b bytes.Buffer
	if err := CheckRefRules(context.Background(), c, refPool{err: errors.New("x")}, slog.New(slog.NewTextHandler(&b, nil))); err != nil ||
		!strings.Contains(b.String(), "repo pattern") {
		t.Fatalf("pattern: %v %s", err, b.String())
	}
}

func TestImages(t *testing.T) {
	uri := t.TempDir()
	c := cfgWith(t, uri, "a", "b")
	if ims, err := Images(c); err != nil || len(ims) != 0 {
		t.Fatalf("unmanaged: %v %v", ims, err)
	}
	for _, n := range []string{"a", "b"} {
		cs := c.Volumes[n].Source.Clone
		cs.Backend, cs.Image.Size = "btrfs", "1GiB"
	}
	ims, err := Images(c)
	if err != nil || len(ims) != 1 {
		t.Fatalf("shared uri once: %v %v", ims, err)
	}
	want := diskimg.Image{File: filepath.Clean(uri) + ".img", Mount: uri, SizeMB: 1024, NoExec: true, FS: "btrfs"}
	if ims[0] != want {
		t.Fatalf("image = %+v", ims[0])
	}
	c.Volumes["a"].Source.Clone.Image.Size = "bad"
	if _, err := Images(c); err == nil {
		t.Fatal("bad size accepted")
	}
	c.Volumes["a"].Source.Clone.Image.Size = "1GiB"
	c.Volumes["a"].Source.Clone.Backend = "fake"
	if _, err := Images(c); err == nil || !strings.Contains(err.Error(), "no managed image") {
		t.Fatalf("backend without image: %v", err)
	}
}

type imgOps struct {
	mounted   map[string]bool
	ensureErr error
	dio       bool
	ensured   []string
}

func (o *imgOps) ops() ImageOps {
	return ImageOps{
		Ensure: func(im diskimg.Image) (string, error) {
			o.ensured = append(o.ensured, im.File)
			if o.ensureErr == nil {
				o.mounted[im.Mount] = true
			}
			return "created", o.ensureErr
		},
		DirectIO: func(string) (bool, error) { return o.dio, nil },
		Mounted:  func(d string) bool { return o.mounted[d] },
	}
}

func managedCfg(t *testing.T, uri string) *config.Config {
	c := cfgWith(t, uri, "data")
	cs := c.Volumes["data"].Source.Clone
	cs.Backend, cs.Image.Size = "btrfs", "64MiB"
	return c
}

func TestSetupImages(t *testing.T) {
	uri := t.TempDir()
	c := managedCfg(t, uri)
	var b bytes.Buffer
	log := slog.New(slog.NewTextHandler(&b, nil))
	o := &imgOps{mounted: map[string]bool{}}
	if err := SetupImages(c, o.ops(), log); err != nil {
		t.Fatal(err)
	}
	if len(o.ensured) != 1 || !strings.Contains(b.String(), "without direct I/O") {
		t.Fatalf("ensured %v, log %s", o.ensured, b.String())
	}
	o = &imgOps{mounted: map[string]bool{}, ensureErr: errors.New("mkfs")}
	if err := SetupImages(c, o.ops(), log); err == nil || !strings.Contains(err.Error(), "mkfs") {
		t.Fatalf("ensure error: %v", err)
	}
	o = &imgOps{mounted: map[string]bool{}, dio: true}
	ops := o.ops()
	ops.Ensure = func(diskimg.Image) (string, error) { return "created", nil }
	if err := SetupImages(c, ops, log); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Fatalf("not mounted: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uri, "data"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetupImages(c, o.ops(), log); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("non-empty uri: %v", err)
	}
	c.Volumes["data"].Source.Clone.Image.Size = "bad"
	if err := SetupImages(c, o.ops(), log); err == nil {
		t.Fatal("bad size accepted")
	}
}
