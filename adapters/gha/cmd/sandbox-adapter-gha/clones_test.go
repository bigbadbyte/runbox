package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/privhelper"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
	"github.com/bigbadbyte/runbox/adapters/gha/testutil"
)

// cloneYAML is a config with the cloned volume "data" on uri.
func cloneYAML(uri string) string {
	return "volumes: {data: {mountPath: /data, source: {clone: {uri: " + uri + ", refresh: {when: [{repo: o/r}]}}}}}\n"
}

func loadClones(t *testing.T, uri string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte("url: https://github.com/acme\nname: acme\ntoken: t\n" + cloneYAML(uri)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// cloneDeps fake the clone backend and the staging.
func cloneDeps(d deps, be clonevol.Backend) deps {
	d.cloneBackend = func(string) (clonevol.Backend, error) { return be, nil }
	st := &stage.Fake{}
	d.stager = func(string) stage.Stager { return st }
	return d
}

func TestCloneOptionsAndImageOps(t *testing.T) {
	d := testDeps(newEngine())
	if _, ok := d.cloneOptions().Stager.(stage.Host); !ok {
		t.Fatal("default stager is not the host's")
	}
	d.stager = func(string) stage.Stager { return stage.Checker{} } // no Unstage: host stager kept
	if _, ok := d.cloneOptions().Stager.(stage.Host); !ok {
		t.Fatal("non-clone stager used")
	}
	if ops := d.imageOps(); ops.Ensure == nil || ops.DirectIO == nil || ops.Mounted == nil {
		t.Fatal("default image ops incomplete")
	}
	if _, err := d.imageOps().Ensure(diskimg.Image{}); err == nil {
		t.Fatal("zero-size image accepted")
	}
	mine := &clonemgr.ImageOps{}
	d.images = mine
	if ops := d.imageOps(); ops.Ensure != nil {
		t.Fatal("override ignored")
	}
}

func TestSetupClones(t *testing.T) {
	d := cloneDeps(testDeps(newEngine()), testutil.NewFakeClone())
	if err := setupClones(oneProfile(config.Default()), false, d); err != nil {
		t.Fatal(err)
	}
	uri := t.TempDir()
	c := loadClones(t, uri)
	if err := setupClones(oneProfile(c), true, d); err != nil {
		t.Fatal(err)
	}
	if err := setupClones(oneProfile(c), false, d); err != nil {
		t.Fatal(err)
	}
	c.Volumes["data"].Source.Clone.Image.Size = "64MiB"
	d.images = &clonemgr.ImageOps{
		Ensure:   func(diskimg.Image) (string, error) { return "", errors.New("mkfs missing") },
		DirectIO: func(string) (bool, error) { return true, nil },
		Mounted:  func(string) bool { return false },
	}
	if err := setupClones(oneProfile(c), false, d); err == nil || !strings.Contains(err.Error(), "mkfs missing") {
		t.Fatalf("image: %v", err)
	}
}

func TestCloneDoer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := cloneDeps(testDeps(newEngine()), testutil.NewFakeClone())
	if do, err := cloneDoer(ctx, oneProfile(config.Default()), d); do != nil || err != nil {
		t.Fatalf("no clones: %v %v", do, err)
	}
	c := loadClones(t, t.TempDir())
	if _, err := cloneDoer(ctx, oneProfile(c), d); err == nil || !strings.Contains(err.Error(), "need root") {
		t.Fatalf("non-root: %v", err)
	}
	d.isChild = func() bool { return true }
	d.helper = func() (privhelper.Caller, bool) { return nil, false }
	if _, err := cloneDoer(ctx, oneProfile(c), d); err == nil || !strings.Contains(err.Error(), "fd 3") {
		t.Fatalf("no helper: %v", err)
	}
	d.helper = func() (privhelper.Caller, bool) { return privhelper.Client{}.C, true }
	if do, err := cloneDoer(ctx, oneProfile(c), d); err != nil {
		t.Fatal(err)
	} else if _, ok := do.(privhelper.CloneClient); !ok {
		t.Fatalf("child doer %T", do)
	}
	d.isChild = func() bool { return false }
	d.geteuid = func() int { return 0 }
	do, err := cloneDoer(ctx, oneProfile(c), d)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := do.(*clonemgr.Manager); !ok {
		t.Fatalf("root doer %T", do)
	}
	d.cloneBackend = func(string) (clonevol.Backend, error) { return nil, errors.New("no btrfs") }
	if _, err := cloneDoer(ctx, oneProfile(c), d); err == nil {
		t.Fatal("backend error ignored")
	}
}

func TestRunnerVolumes(t *testing.T) {
	d := cloneDeps(testDeps(newEngine()), testutil.NewFakeClone())
	if vs, err := runnerVolumes(defProfile(config.Default()), &fakePool{}, nil, nil, d); vs != nil || err != nil {
		t.Fatalf("none: %v %v", vs, err)
	}
	c := loadClones(t, t.TempDir())
	if _, err := runnerVolumes(defProfile(c), &fakePool{}, nil, nil, d); err == nil {
		t.Fatal("no clone manager accepted")
	}
	cm, err := cloneServer(oneProfile(c), d)
	if err != nil {
		t.Fatal(err)
	}
	vs, err := runnerVolumes(defProfile(c), &fakePool{}, cm, nil, d)
	if err != nil || len(vs) != 1 || vs[0].Name() != "data" {
		t.Fatalf("root: %v %v", vs, err)
	}
	vs, err = runnerVolumes(config.Profile{ID: "big", Config: c}, &fakePool{}, cm, nil, d)
	if err != nil || len(vs) != 1 || vs[0].Name() != "data" {
		t.Fatalf("aux: %v %v", vs, err)
	}
}

func TestVolumeRollback(t *testing.T) {
	be := testutil.NewFakeClone()
	d := cloneDeps(testDeps(newEngine()), be)
	uri := t.TempDir()
	cfg := writeConfigExtra(t, "", cloneYAML(uri))
	var out strings.Builder
	if err := run(context.Background(), []string{"-config", cfg, "-volume-rollback", "data", "-profile", "default"}, &out, d); err == nil ||
		!strings.Contains(err.Error(), "needs root") {
		t.Fatalf("non-root: %v", err)
	}
	d.geteuid = func() int { return 0 }
	for _, s := range []string{"active", "previous"} {
		if err := be.Snapshot("", filepath.Join(uri, s), false); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(context.Background(), []string{"-config", cfg, "-volume-rollback", "data", "-profile", "default"}, &out, d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "active again") {
		t.Fatalf("out = %s", out.String())
	}
}

// The root parent serves clone ops to the child through the helper.
func TestHelperServeClones(t *testing.T) {
	d := cloneDeps(testDeps(newEngine()), testutil.NewFakeClone())
	c := loadClones(t, t.TempDir())
	cm, err := cloneServer(oneProfile(c), d)
	if err != nil || cm == nil {
		t.Fatalf("server: %v %v", cm, err)
	}
	serve, _ := helperServe(oneProfile(c), "/s", deps{}, cm)
	if serve == nil {
		t.Fatal("clones: no helper")
	}
	p, ch, err := privhelper.Pair()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serve(p) }()
	conn := privhelper.NewConn(ch)
	cl := privhelper.CloneClient{C: conn}
	if _, err := cl.Prepare("data", "gha-acme-0123abcd"); err != nil {
		t.Fatal(err)
	}
	if names, err := cl.Runners("data"); err != nil || len(names) != 1 {
		t.Fatalf("runners %v %v", names, err)
	}
	if _, err := cl.Prepare("other", "gha-acme-0123abcd"); err == nil {
		t.Fatal("unknown volume served")
	}
	_ = conn.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// As root with user: and cloned volumes, the parent runs the clone
// manager and serves it; the root phase prepared the pool.
func TestRunDropsWithClones(t *testing.T) {
	var calls []dropCall
	var chowned []string
	d := cloneDeps(rootDeps(t, 0, &calls, &chowned), testutil.NewFakeClone())
	uri := t.TempDir()
	cfg := writeConfigExtra(t, "", "user: "+me(t)+"\n"+cloneYAML(uri))
	if err := run(context.Background(), []string{"-config", cfg}, &strings.Builder{}, d); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || !calls[0].serve {
		t.Fatalf("drop %+v", calls)
	}
	if _, err := os.Stat(filepath.Join(uri, "clones")); err != nil {
		t.Fatalf("pool not set up: %v", err)
	}
	d.cloneBackend = func(string) (clonevol.Backend, error) { return nil, errors.New("no btrfs") }
	if err := run(context.Background(), []string{"-config", cfg}, &strings.Builder{}, d); err == nil || !strings.Contains(err.Error(), "no btrfs") {
		t.Fatalf("backend: %v", err)
	}
}

// metrics.listen with cloned volumes: segment clonevol reports each pool
// once (its volumes sorted), through the doer; a failing doer leaves the
// sizes out.
func TestCloneMetrics(t *testing.T) {
	d := cloneDeps(testDeps(newEngine()), testutil.NewFakeClone())
	c := loadClones(t, t.TempDir())
	res := oneProfile(c)
	reg := metrics.NewRegistry("1")
	cloneMetrics(res, reg, nil)
	res.MetricsListen = "127.0.0.1:0"
	cm, err := cloneServer(res, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cm.Prepare("data", "gha-acme-0123abcd"); err != nil {
		t.Fatal(err)
	}
	cloneMetrics(res, reg, cm)
	out := scrape(t, reg, "?segments=clonevol")
	for _, want := range []string{`gha_scaleset_volume_clone_bytes{kind="own"`, `gha_scaleset_volume_fs_free_bytes{layer="pool"`, `volume="data"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %s:\n%s", want, out)
		}
	}
	st := poolStats(metrics.CloneStats{URI: "/u"}, &failingStats{cm}, "data")
	if st.ActiveBytes != -1 || st.LatestBytes != -1 || st.Layers != nil {
		t.Fatalf("unknown stats reported: %+v", st)
	}
}

// failingStats is a doer whose Stats fails.
type failingStats struct{ clonemgr.Doer }

func (failingStats) Stats(string) (clonemgr.Stats, error) {
	return clonemgr.Stats{}, errors.New("helper gone")
}
