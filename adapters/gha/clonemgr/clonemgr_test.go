package clonemgr

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
	"github.com/bigbadbyte/runbox/adapters/gha/testutil"
)

const runner = "gha-0123abcd"

// cfgWith is a config with cloned volumes named names, all on one uri
// (names starting "ne": staged, managed flags plus noexec; others: suid,dev
// and exec, so not staged).
func cfgWith(t *testing.T, uri string, names ...string) *config.Config {
	t.Helper()
	c := config.Default()
	if c.Volumes == nil {
		c.Volumes = config.VolumesConfig{}
	}
	for _, n := range names {
		mode, flags := "rwx", []string{"suid", "dev"}
		if strings.HasPrefix(n, "ne") {
			mode, flags = "rw", nil
		}
		c.Volumes[n] = config.Volume{MountPath: "/mnt/" + n, Mode: mode, Flags: flags, Source: config.VolumeSource{Clone: &config.CloneSource{
			Backend: "fake", URI: uri, Refresh: config.RefreshPolicy{Interval: config.Duration{Duration: time.Minute},
				When: []config.RefreshRule{{Repo: "o/r"}}}}}}
	}
	return c
}

// root is c as the root profile.
func root(c *config.Config) []config.Profile {
	return []config.Profile{{ID: config.DefaultProfile, Config: c}}
}

type fixture struct {
	be  *testutil.FakeClone
	st  *stage.Fake
	m   *Manager
	uri string
	log *bytes.Buffer
}

func newFixture(t *testing.T, names ...string) *fixture {
	t.Helper()
	f := &fixture{be: testutil.NewFakeClone(), st: &stage.Fake{}, uri: t.TempDir(), log: &bytes.Buffer{}}
	m, err := Open(root(cfgWith(t, f.uri, names...)), f.opts())
	if err != nil {
		t.Fatal(err)
	}
	f.m = m
	return f
}

func (f *fixture) opts() Options {
	return Options{Backend: func(string) (clonevol.Backend, error) { return f.be, nil }, Stager: f.st,
		Log: slog.New(slog.NewTextHandler(f.log, nil))}
}

func TestOpenNone(t *testing.T) {
	m, err := Open(root(config.Default()), Options{})
	if m != nil || err != nil {
		t.Fatalf("no clones: %v %v", m, err)
	}
}

func TestOpenBackendError(t *testing.T) {
	c := cfgWith(t, t.TempDir(), "data")
	o := Options{Backend: func(string) (clonevol.Backend, error) { return nil, errors.New("nope") }}
	if _, err := Open(root(c), o); err == nil || !strings.Contains(err.Error(), "volumes.data") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenBadVolume(t *testing.T) {
	c := cfgWith(t, t.TempDir(), "data")
	x := c.Volumes["data"]
	x.Mode = "q"
	c.Volumes["data"] = x
	if _, err := Open(root(c), Options{}); err == nil {
		t.Fatal("bad mode accepted")
	}
	x.Mode = "rwx"
	x.Source.Clone.Space.Warn = "nonsense"
	c.Volumes["data"] = x
	o := Options{Backend: func(string) (clonevol.Backend, error) { return testutil.NewFakeClone(), nil }}
	if _, err := Open(root(c), o); err == nil || !strings.Contains(err.Error(), "space") {
		t.Fatalf("bad space: %v", err)
	}
	x.Source.Clone.Space.Warn = ""
	x.Source.Clone.Refresh.Prepare = []config.PrepareStep{{Type: "nosuch"}}
	c.Volumes["data"] = x
	if _, err := Open(root(c), o); err == nil || !strings.Contains(err.Error(), "prepare[0]") {
		t.Fatalf("bad step: %v", err)
	}
}

func TestSharedPoolAndVolumes(t *testing.T) {
	f := newFixture(t, "data", "nedata")
	if len(f.m.pools) != 1 {
		t.Fatalf("pools = %d, want one shared", len(f.m.pools))
	}
	vs := f.m.Volumes()
	if got := Names(vs); !slices.Equal(got, []string{"data", "nedata"}) {
		t.Fatalf("names = %v", got)
	}
	if vs[0].Staged() || !vs[1].Staged() {
		t.Fatalf("staged: %+v", vs)
	}
	if got := vs[0].Source("/st", runner); got != filepath.Join(f.uri, "clones", runner) {
		t.Fatalf("source = %s", got)
	}
	if got := vs[1].Source("/st", runner); !strings.HasPrefix(got, "/st/clone-nedata-"+runner+"-") {
		t.Fatalf("staged source = %s", got)
	}
}

// An aux profile's volumes are keyed "<id>.<name>"; profiles on one uri
// share its pool.
func TestAuxProfileKeys(t *testing.T) {
	if Key(config.DefaultProfile, "data") != "data" || Key("big", "data") != "big.data" {
		t.Fatal("keys")
	}
	be, uri := testutil.NewFakeClone(), t.TempDir()
	o := Options{Backend: func(string) (clonevol.Backend, error) { return be, nil }, Stager: &stage.Fake{}}
	m, err := Open(append(root(cfgWith(t, uri, "data")), config.Profile{ID: "big", Config: cfgWith(t, uri, "data", "nedata")}), o)
	if err != nil {
		t.Fatal(err)
	}
	if got := Names(m.Volumes()); !slices.Equal(got, []string{"big.data", "big.nedata", "data"}) || len(m.pools) != 1 {
		t.Fatalf("names %v pools %d", got, len(m.pools))
	}
	if _, err := m.Prepare("big.data", runner); err != nil {
		t.Fatal(err)
	}
	bad := cfgWith(t, uri, "data")
	x := bad.Volumes["data"]
	x.Mode = "q"
	bad.Volumes["data"] = x
	if _, err := Open([]config.Profile{{ID: "big", Config: bad}}, o); err == nil {
		t.Fatal("bad aux volume")
	}
}

func TestPrepareReleaseRunners(t *testing.T) {
	f := newFixture(t, "data", "nedata")
	if _, err := f.m.Prepare("data", runner); err != nil {
		t.Fatal(err)
	}
	if len(f.st.Calls) != 0 {
		t.Fatalf("unstaged volume staged: %v", f.st.Calls)
	}
	if _, err := f.m.Prepare("nedata", runner); err != nil {
		t.Fatal(err)
	}
	if len(f.st.Calls) != 1 || !strings.HasPrefix(f.st.Calls[0], "clone-nedata-"+runner+"=") {
		t.Fatalf("stage calls = %v", f.st.Calls)
	}
	names, err := f.m.Runners("data")
	if err != nil || !slices.Equal(names, []string{runner}) {
		t.Fatalf("runners = %v %v", names, err)
	}
	if err := f.m.Release("nedata", runner); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.st.Unstaged, []string{"clone-nedata-" + runner}) {
		t.Fatalf("unstaged = %v", f.st.Unstaged)
	}
	if names, _ := f.m.Runners("data"); len(names) != 0 {
		t.Fatalf("after release: %v", names)
	}
}

func TestPrepareErrors(t *testing.T) {
	f := newFixture(t, "nedata")
	for _, call := range []func() error{
		func() error { _, err := f.m.Prepare("x", runner); return err },
		func() error { return f.m.Release("x", runner) },
		func() error { _, err := f.m.Runners("x"); return err },
		func() error { _, err := f.m.Promote("x", runner); return err },
		func() error { _, _, err := f.m.Open("x"); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "not a cloned volume") {
			t.Fatalf("unknown volume: %v", err)
		}
	}
	f.st.Err = errors.New("mount failed")
	if _, err := f.m.Prepare("nedata", runner); err == nil {
		t.Fatal("stage failure ignored")
	}
	if names, _ := f.m.Runners("nedata"); len(names) != 0 {
		t.Fatalf("clone kept after stage failure: %v", names)
	}
	f.st.Err = nil
	f.be.Fail["Snapshot"] = errors.New("snap")
	if _, err := f.m.Prepare("nedata", runner); err == nil {
		t.Fatal("snapshot failure ignored")
	}
}

type failUnstage struct{ *stage.Fake }

func (failUnstage) Unstage(string) error { return errors.New("busy") }

func TestReleaseUnstageFailureLogged(t *testing.T) {
	f := newFixture(t, "nedata")
	f.m.st = failUnstage{f.st}
	if _, err := f.m.Prepare("nedata", runner); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Release("nedata", runner); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.log.String(), "staging mount") {
		t.Fatalf("log = %s", f.log)
	}
}

func TestPromoteAndSwap(t *testing.T) {
	f := newFixture(t, "data")
	if _, err := f.m.Prepare("data", runner); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.uri, "clones", runner, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := f.m.Promote("data", runner)
	if err != nil || res.Result != "promoted" {
		t.Fatalf("promote = %s %v", res, err)
	}
	if !strings.Contains(f.log.String(), "next base") {
		t.Fatalf("log = %s", f.log)
	}
	p := f.m.pools[f.uri]
	p.swap()
	if _, err := os.Stat(filepath.Join(f.uri, "active", "f")); err != nil {
		t.Fatalf("not active after swap: %v", err)
	}
	if !strings.Contains(f.log.String(), "new clone base active") {
		t.Fatalf("log = %s", f.log)
	}
	if res, err := f.m.Promote("data", "gha-ffffffff"); err == nil || res.Result != "failed" {
		t.Fatalf("no clone: %s %v", res, err)
	}
	if !strings.Contains(f.log.String(), "promotion failed") {
		t.Fatalf("log = %s", f.log)
	}
}

func TestSwapError(t *testing.T) {
	f := newFixture(t, "data")
	p := f.m.pools[f.uri]
	if err := os.MkdirAll(filepath.Join(f.uri, "latest"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.uri, "active"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.uri, "previous"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.be.Fail["Delete"] = errors.New("busy")
	p.swap()
	if !strings.Contains(f.log.String(), "clone base swap") {
		t.Fatalf("log = %s", f.log)
	}
}

func TestOpenGate(t *testing.T) {
	f := newFixture(t, "data")
	if open, why, err := f.m.Open("data"); !open || why != "" || err != nil {
		t.Fatalf("open = %v %q %v", open, why, err)
	}
	f.be.SetFree(1 << 20)
	f.m.pools[f.uri].checkSpace()
	if open, why, _ := f.m.Open("data"); open || why != "space" {
		t.Fatalf("short: %v %q", open, why)
	}
	if !strings.Contains(f.log.String(), "below its free-space reserve") {
		t.Fatalf("log = %s", f.log)
	}
}

func TestRun(t *testing.T) {
	old := SpaceEvery
	SpaceEvery = time.Millisecond
	defer func() { SpaceEvery = old }()
	f := newFixture(t, "data")
	f.m.pools[f.uri].every = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.m.Run(ctx); close(done) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end")
	}
}

func TestSpaceAlarm(t *testing.T) {
	var b bytes.Buffer
	a := &spaceAlarm{log: slog.New(slog.NewTextHandler(&b, nil))}
	a.observe([]clonevol.SpaceState{{Layer: "pool"}})
	if b.Len() != 0 {
		t.Fatalf("first ok logged: %s", b.String())
	}
	a.observe([]clonevol.SpaceState{{Layer: "pool", Warn: true}})
	a.observe([]clonevol.SpaceState{{Layer: "pool", Warn: true}})
	a.observe([]clonevol.SpaceState{{Layer: "pool", Err: errors.New("statfs")}})
	a.observe([]clonevol.SpaceState{{Layer: "pool", Short: true}})
	a.observe([]clonevol.SpaceState{{Layer: "pool"}})
	out := b.String()
	for _, want := range []string{"low on free space", "below its free-space reserve", "has room again"} {
		if strings.Count(out, want) != 1 {
			t.Fatalf("%q not logged once: %s", want, out)
		}
	}
}

func TestCloneState(t *testing.T) {
	d := t.TempDir()
	if s := cloneState(d); !strings.Contains(s, "mode=") || !strings.Contains(s, "owner=") {
		t.Fatalf("state = %s", s)
	}
	if s := cloneState(filepath.Join(d, "nope")); !strings.HasPrefix(s, "stat:") {
		t.Fatalf("state = %s", s)
	}
	f := filepath.Join(d, "file")
	_ = os.WriteFile(f, nil, 0o644)
	if s := cloneState(f); !strings.Contains(s, "list=") {
		t.Fatalf("state = %s", s)
	}
}

func TestDefaultBackend(t *testing.T) {
	if _, err := (Options{}).backend("nosuch"); err == nil {
		t.Fatal("unknown backend accepted")
	}
	if b, err := (Options{}).backend("btrfs"); err != nil || b.Name() != "btrfs" {
		t.Fatalf("btrfs: %v %v", b, err)
	}
}

// Prepare times a new clone only; Stats reports the pool and its layers;
// a skip carries its reason.
func TestCloneMetrics(t *testing.T) {
	f := newFixture(t, "data")
	if secs, err := f.m.Prepare("data", runner); err != nil || secs < 0 {
		t.Fatalf("new clone: %v %v", secs, err)
	}
	if secs, err := f.m.Prepare("data", runner); err != nil || secs >= 0 {
		t.Fatalf("existing clone: %v %v", secs, err)
	}
	st, err := f.m.Stats("data")
	if err != nil || len(st.Layers) != 1 || st.Layers[0].Name != "pool" || st.ActiveBytes != -1 {
		t.Fatalf("stats %+v %v", st, err)
	}
	if _, ok := st.Clones[runner]; !ok {
		t.Fatalf("clone missing: %+v", st.Clones)
	}
	if _, err := f.m.Stats("x"); err == nil {
		t.Fatal("unknown volume")
	}
	f.be.SetFree(1)
	f.m.pools[f.uri].checkSpace()
	if res, err := f.m.Promote("data", runner); res != (Promotion{Result: "skipped", Reason: "low_space"}) {
		t.Fatalf("low space: %+v %v", res, err)
	}
	if st, _ := f.m.Stats("data"); !st.Layers[0].BelowReserve {
		t.Fatalf("not below reserve: %+v", st.Layers)
	}
	for _, tc := range []struct {
		res  string
		err  error
		want string
	}{{"skipped", clonevol.ErrTooLarge, "too_large"}, {"skipped", nil, "low_space"}, {"failed", errors.New("x"), ""}, {"promoted", nil, ""}} {
		if got := skipReason(tc.res, tc.err); got != tc.want {
			t.Errorf("%s %v: %q", tc.res, tc.err, got)
		}
	}
}
