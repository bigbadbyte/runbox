package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/ci"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/clonevol"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/metrics"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/privdrop"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/testutil"
)

func cloneVolume(uri string) config.Volume {
	return config.Volume{MountPath: config.DockerMountPath, MaxSize: "1GiB", Source: config.VolumeSource{Clone: &config.CloneSource{
		Backend: "fake", URI: uri, MaxSize: "100MiB", Refresh: config.RefreshPolicy{Interval: config.Duration{Duration: time.Minute},
			When:    []config.RefreshRule{{Repo: "org/app", Events: []string{"push"}, Result: "succeeded"}},
			Prepare: []config.PrepareStep{{Type: "files", Delete: []string{"tmp/.*"}}}}}}}
}

// The daemon side: Prepare clones, Finished promotes only matching jobs
// (with the prepare steps applied), Release removes the clone; metrics
// count each outcome.
func TestCloneDiskFlow(t *testing.T) {
	be := testutil.NewFakeClone()
	var got []string
	pool, err := openPool(be, cloneVolume(t.TempDir()), func(r, why string) { got = append(got, r+":"+why) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	cd := &cloneDisk{pool: pool, log: discard()}
	dd, wd, err := cd.Prepare("r1")
	if err != nil || wd != "" || !strings.HasSuffix(dd, "/clones/r1") {
		t.Fatalf("prepare: %s %s %v", dd, wd, err)
	}
	_ = os.MkdirAll(filepath.Join(dd, "image"), 0o755)
	_ = os.WriteFile(filepath.Join(dd, "image", "l"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(dd, "tmp"), 0o755)
	_ = os.WriteFile(filepath.Join(dd, "tmp", "junk"), []byte("j"), 0o644)
	ctx := context.Background()
	cd.Finished(ctx, "r1", scaler.JobInfo{Repo: "fork/app", Event: "push", Result: "succeeded"})
	cd.Finished(ctx, "r1", scaler.JobInfo{Repo: "org/app", Event: "pull_request", Result: "succeeded"})
	if len(got) != 0 {
		t.Fatalf("non-matching jobs must not reach promotion: %v", got)
	}
	cd.Finished(ctx, "r1", scaler.JobInfo{Repo: "org/app", Event: "push", Result: "succeeded"})
	if strings.Join(got, ",") != "promoted:" {
		t.Fatalf("promotion: %v", got)
	}
	if ok, err := pool.Swap(); !ok || err != nil {
		t.Fatalf("swap: %v %v", ok, err)
	}
	d2, _, _ := cd.Prepare("r2")
	if _, err := os.Stat(filepath.Join(d2, "image", "l")); err != nil {
		t.Fatal("r2 clones the promoted base")
	}
	if _, err := os.Stat(filepath.Join(d2, "tmp", "junk")); err == nil {
		t.Fatal("prepare steps removed tmp/ before promotion")
	}
	if err := cd.Release("r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dd); err == nil {
		t.Fatal("release removes the clone")
	}
}

// Low space: the runner still starts, with an empty plain directory.
func TestCloneDiskLowSpaceFallback(t *testing.T) {
	be := testutil.NewFakeClone()
	pool, _ := openPool(be, cloneVolume(t.TempDir()), nil, nil)
	be.SetFree(1)
	dir := filepath.Join(t.TempDir(), "plain")
	cd := &cloneDisk{pool: pool, log: discard(), fallback: func(string) (string, error) { return dir, os.MkdirAll(dir, 0o710) }}
	d, _, err := cd.Prepare("r1")
	if err != nil || d != dir {
		t.Fatalf("fallback: %s %v", d, err)
	}
	cd2 := &cloneDisk{pool: pool, log: discard()}
	if _, _, err := cd2.Prepare("r2"); err == nil {
		t.Fatal("without a fallback the refusal surfaces")
	}
}

// One pool per URI: profiles sharing volumes.docker share its pool; the
// clone replaces a plain disk in the scaler; stats appear on /metrics.
func TestCloneDiskOfDaemon(t *testing.T) {
	prev := cloneBackendOf
	be := testutil.NewFakeClone()
	cloneBackendOf = func(string) (clonevol.Backend, error) { return be, nil }
	t.Cleanup(func() { cloneBackendOf = prev })
	uri := t.TempDir()
	p := supProfile("a", 1)
	p.Config.Volumes = config.VolumesConfig{config.VolDocker: cloneVolume(uri)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &daemon{log: discard(), rec: metrics.New("t")}
	d.cloneCtx, d.cloneStats = ctx, metrics.NewCloneCollector()
	pm := d.rec.Profile(metrics.ProfileID{Profile: "a", ScaleSet: "a", Driver: "github"})
	a, err := d.cloneDiskOf(p, pm, discard(), nil)
	if err != nil || a == nil {
		t.Fatalf("cloneDiskOf: %v", err)
	}
	b, _ := d.cloneDiskOf(p, pm, discard(), nil)
	if a.pool != b.pool {
		t.Fatal("same URI, same pool")
	}
	none, err := d.cloneDiskOf(supProfile("plain", 1), pm, discard(), nil)
	if none != nil || err != nil {
		t.Fatal("no cloned volume: no cloneDisk")
	}
	if got := clonePoolDirs(&config.Resolved{Profiles: []config.Profile{p}}); len(got) != 1 || got[0] != uri {
		t.Fatalf("pool dirs %v", got)
	}
	_, _, _ = a.Prepare("r1")
	s := cloneStatsOf(a.pool, uri, "fake", 1<<30, 100<<20)
	if s.VolumeLimit != 1<<30 || s.BaseLimit != 100<<20 || len(s.Clones) != 1 || s.ActiveBytes != -1 {
		t.Fatalf("stats %+v", s)
	}
}

func TestPlainDockerDir(t *testing.T) {
	if filepath.Dir(filepath.Join(diskRoot, "plain-x")) != diskRoot {
		t.Fatal("plain dirs live under the disk root")
	}
}

func TestCheckClonePoolAndRollback(t *testing.T) {
	prev := cloneBackendOf
	be := testutil.NewFakeClone()
	cloneBackendOf = func(string) (clonevol.Backend, error) { return be, nil }
	t.Cleanup(func() { cloneBackendOf = prev })
	uri := t.TempDir()
	p := supProfile("a", 1)
	p.Config.Volumes = config.VolumesConfig{config.VolDocker: cloneVolume(uri)}
	if err := checkClonePool(p); err != nil {
		t.Fatal(err)
	}
	be.SetFree(1) // warns, doesn't fail
	if err := checkClonePool(p); err != nil {
		t.Fatal(err)
	}
	missing := supProfile("b", 1)
	missing.Config.Volumes = config.VolumesConfig{config.VolDocker: cloneVolume(filepath.Join(uri, "nope"))}
	if err := checkClonePool(missing); err == nil || !strings.Contains(err.Error(), "must be an existing directory") {
		t.Fatalf("missing uri: %v", err)
	}
	if checkClonePool(supProfile("plain", 1)) != nil {
		t.Fatal("no cloned volume, nothing to check")
	}
	// rollback: nothing to roll back to yet, then one level
	var out strings.Builder
	res := &config.Resolved{Profiles: []config.Profile{p, supProfile("plain", 1)}}
	if volumeRollback(res, &out) != 1 || !strings.Contains(out.String(), "no previous base") || !strings.Contains(out.String(), "not a cloned volume") {
		t.Fatalf("rollback without previous: %s", out.String())
	}
	be.SetFree(1 << 40)
	promote := func(content string) { // one generation: stage and make it active
		pool, err := openPool(be, cloneVolume(uri), nil, nil) // fresh pool: no interval pending
		if err != nil {
			t.Fatal(err)
		}
		d, _ := pool.Clone(context.Background(), "gen")
		_ = os.WriteFile(filepath.Join(d, "f"), []byte(content), 0o644)
		if _, err := pool.Promote(context.Background(), "gen"); err != nil {
			t.Fatal(err)
		}
		_ = pool.Release("gen")
		if ok, err := pool.Swap(); !ok || err != nil {
			t.Fatalf("swap: %v %v", ok, err)
		}
	}
	promote("one")
	promote("two")
	if b, _ := os.ReadFile(filepath.Join(uri, "active", "f")); string(b) != "two" {
		t.Fatalf("active before rollback: %q", b)
	}
	out.Reset()
	if code := volumeRollback(&config.Resolved{Profiles: []config.Profile{p}}, &out); code != 0 {
		t.Fatalf("rollback: %s", out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(uri, "active", "f")); string(b) != "one" {
		t.Fatalf("rollback restores the first base, got %q", b)
	}
}

func TestKeptCaps(t *testing.T) {
	none := &config.Resolved{Profiles: []config.Profile{supProfile("a", 1)}}
	if keptCaps(none) != nil {
		t.Fatal("nothing privileged: no caps")
	}
	vol := supProfile("v", 1)
	vol.Config.Volumes = config.VolumesConfig{"shared": {HostPath: "/s"}}
	if got := capNames(keptCaps(&config.Resolved{Profiles: []config.Profile{vol}})); got != capNames(privdrop.VolumeCaps) {
		t.Fatalf("volumes: %s", got)
	}
	cl := supProfile("c", 1)
	cl.Config.Volumes = config.VolumesConfig{config.VolDocker: cloneVolume("/c")}
	if got := capNames(keptCaps(&config.Resolved{Profiles: []config.Profile{vol, cl}})); got != capNames(privdrop.CloneCaps) {
		t.Fatalf("cloned volume: %s", got)
	}
}

type refPoolFake struct {
	ci.Pool
	checked []string
	err     error
	ref     ci.RunRef
}

func (f *refPoolFake) RunRef(context.Context, string, string, string) (ci.RunRef, error) {
	return f.ref, f.err
}
func (f *refPoolFake) CheckRefAccess(_ context.Context, o, r string) error {
	f.checked = append(f.checked, o+"/"+r)
	return f.err
}

func TestCheckRefRules(t *testing.T) {
	yes := true
	p := supProfile("a", 1)
	v := cloneVolume("/c")
	v.Source.Clone.Refresh.When = []config.RefreshRule{
		{Repo: `org/app\.web`, ProtectedRef: &yes},
		{Repo: "org/.*", Refs: []string{"refs/heads/main"}},
		{Repo: "org/plain"}, // no ref fields: not checked
	}
	p.Config.Volumes = config.VolumesConfig{config.VolDocker: v}
	f := &refPoolFake{}
	if err := checkRefRules(context.Background(), p, f, discard()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.checked, ",") != "org/app.web" {
		t.Fatalf("checked %v (literal repos with ref rules only)", f.checked)
	}
	f.err = errors.New("read workflow runs (App permission Actions: Read): 404")
	if err := checkRefRules(context.Background(), p, f, discard()); err == nil || !strings.Contains(err.Error(), "when[0]") {
		t.Fatalf("missing permission fails preflight: %v", err)
	}
	if err := checkRefRules(context.Background(), p, &idlePool{}, discard()); err == nil || !strings.Contains(err.Error(), "can't report run refs") {
		t.Fatalf("driver without RefFacts: %v", err)
	}
	if checkRefRules(context.Background(), supProfile("plain", 1), &idlePool{}, discard()) != nil {
		t.Fatal("no cloned volume: nothing to check")
	}
}

// The ref lookup goes to the profile's CI pool with the job's run id.
func TestCloneDiskRefLookup(t *testing.T) {
	f := &refPoolFake{ref: ci.RunRef{Ref: "refs/heads/main", Protected: true}}
	cd := &cloneDisk{log: discard(), refs: f}
	ref, prot, fork, err := cd.refLookup(scaler.JobInfo{Repo: "org/app", WorkflowRunID: "42"})(context.Background())
	if err != nil || ref != "refs/heads/main" || !prot || fork {
		t.Fatalf("%s %v %v %v", ref, prot, fork, err)
	}
	if _, _, _, err := (&cloneDisk{log: discard()}).refLookup(scaler.JobInfo{})(context.Background()); err == nil {
		t.Fatal("no ref source: error (never promote on unknown facts)")
	}
}
