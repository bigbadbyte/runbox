package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
	"github.com/bigbadbyte/runbox/hub"
)

// fakeDoer is a clonemgr.Doer that records calls.
type fakeDoer struct {
	calls   []string
	promote string // result[:reason]
	secs    float64
	err     error
	openErr error
}

func (d *fakeDoer) rec(s string) { d.calls = append(d.calls, s) }

func (d *fakeDoer) Prepare(v, r string) (float64, error) {
	d.rec("prepare " + v + " " + r)
	return d.secs, d.err
}
func (d *fakeDoer) Release(v, r string) error { d.rec("release " + v + " " + r); return d.err }
func (d *fakeDoer) Promote(v, r string) (clonemgr.Promotion, error) {
	d.rec("promote " + v + " " + r)
	res, why, _ := strings.Cut(d.promote, ":")
	return clonemgr.Promotion{Result: res, Reason: why}, d.err
}
func (d *fakeDoer) Stats(string) (clonemgr.Stats, error) { return clonemgr.Stats{}, d.err }
func (d *fakeDoer) Runners(v string) ([]string, error) {
	d.rec("runners " + v)
	return []string{"r"}, d.err
}
func (d *fakeDoer) Open(v string) (bool, string, error) {
	d.rec("open " + v)
	return false, "space", d.openErr
}

type refs struct {
	rr  ci.RunRef
	err error
}

func (r refs) RunRef(context.Context, string, string, string) (ci.RunRef, error) { return r.rr, r.err }
func (refs) CheckRefAccess(context.Context, string, string) error                { return nil }

type promotions struct{ got []string }

func (p *promotions) ClonePromotion(v, res, why string) { p.got = append(p.got, v+":"+res+":"+why) }
func (p *promotions) CloneSetup(v string, s float64) {
	p.got = append(p.got, fmt.Sprintf("%s:setup:%g", v, s))
}

// cloneCfg has the cloned volume "data": promoted from acme/app's main
// branch only (rule on refs) or from acme/lib's successful jobs.
func cloneCfg(t *testing.T) *config.Config {
	t.Helper()
	c := testConfig(t)
	if c.Volumes == nil {
		c.Volumes = config.VolumesConfig{}
	}
	c.Volumes["data"] = config.Volume{MountPath: "/data", Mode: "rw", Source: config.VolumeSource{Clone: &config.CloneSource{
		URI: "/pool", Refresh: config.RefreshPolicy{Interval: config.Duration{Duration: time.Minute}, When: []config.RefreshRule{
			{Repo: "acme/app", Refs: []string{"refs/heads/main"}},
			{Repo: "acme/lib", Result: "success"},
		}}}}}
	return c
}

func cloneVol(t *testing.T, d *fakeDoer, r any, rec CloneRecorder) (*CloneVolume, *bytes.Buffer) {
	t.Helper()
	var b bytes.Buffer
	prof := config.Profile{ID: config.DefaultProfile, Config: cloneCfg(t)}
	vs := CloneVolumes(prof, d, r, rec, slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if len(vs) != 1 || vs[0].Name() != "data" {
		t.Fatalf("volumes = %v", vs)
	}
	return vs[0].(*CloneVolume), &b
}

func TestCloneVolumeDelegates(t *testing.T) {
	d := &fakeDoer{}
	v, b := cloneVol(t, d, nil, nil)
	if err := v.Prepare("gha-1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Release("gha-1"); err != nil {
		t.Fatal(err)
	}
	if names, err := v.Runners(); err != nil || !slices.Equal(names, []string{"r"}) {
		t.Fatalf("runners %v %v", names, err)
	}
	if open, why := v.Open(); open || why != "space" {
		t.Fatalf("open %v %q", open, why)
	}
	d.openErr = errors.New("helper gone")
	if open, why := v.Open(); !open || why != "" || !strings.Contains(b.String(), "cloned volume gate") {
		t.Fatalf("unknown gate: %v %q", open, why)
	}
	want := []string{"prepare data gha-1", "release data gha-1", "runners data", "open data", "open data"}
	if !slices.Equal(d.calls, want) {
		t.Fatalf("calls %q", d.calls)
	}
}

func TestCloneVolumeFinished(t *testing.T) {
	lib := scaler.JobInfo{Repo: "acme/lib", Workflow: "ci.yml", Result: "success"}
	app := scaler.JobInfo{Repo: "acme/app", Workflow: "ci.yml", Result: "success", WorkflowRunID: "7"}
	cases := []struct {
		name    string
		r       any
		j       scaler.JobInfo
		promote string
		err     error
		calls   int
		counts  []string
		log     string
	}{
		{"no rule", nil, scaler.JobInfo{Repo: "other/x"}, "", nil, 0, nil, "reason=rule"},
		{"promoted", nil, lib, "promoted", nil, 1, []string{"data:promoted:"}, "next base"},
		{"skipped", nil, lib, "skipped:low_space", nil, 1, []string{"data:skipped:low_space"}, "reason=low_space"},
		{"skipped err", nil, lib, "skipped:too_large", errors.New("big"), 1, []string{"data:skipped:too_large"}, "err=big"},
		{"failed", nil, lib, "failed", errors.New("io"), 1, []string{"data:failed:"}, "promotion failed"},
		{"no ref facts", nil, app, "", nil, 0, []string{"data:skipped:ref_lookup"}, "reason=ref_lookup"},
		{"ref lookup error", refs{err: errors.New("403")}, app, "", nil, 0, []string{"data:skipped:ref_lookup"}, "run ref lookup failed"},
		{"ref main", refs{rr: ci.RunRef{Ref: "refs/heads/main"}}, app, "promoted", nil, 1, []string{"data:promoted:"}, "next base"},
		{"ref other", refs{rr: ci.RunRef{Ref: "refs/heads/dev"}}, app, "", nil, 0, nil, "reason=rule"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &fakeDoer{promote: tc.promote, err: tc.err}
			rec := &promotions{}
			v, b := cloneVol(t, d, tc.r, rec)
			v.Finished(bg, "gha-1", tc.j)
			if len(d.calls) != tc.calls || !slices.Equal(rec.got, tc.counts) || !strings.Contains(b.String(), tc.log) {
				t.Fatalf("calls %q counts %q log %s", d.calls, rec.got, b.String())
			}
		})
	}
	v, _ := cloneVol(t, &fakeDoer{promote: "promoted"}, nil, nil)
	v.Finished(bg, "gha-1", lib) // no recorder: no panic
}

func TestCloneMounts(t *testing.T) {
	vs := []clonemgr.Volume{
		{Name: "a", URI: "/pa", MountPath: "/a", Flags: stage.Flags{ReadOnly: true}},
		{Name: "b", URI: "/pb", MountPath: "/b", Flags: stage.Flags{NoExec: true}},
	}
	got := cloneMounts(vs, "/st", "gha-1")
	if len(got) != 2 || got[0] != (sandbox.Mount{Source: "/pa/clones/gha-1", Target: "/a", ReadOnly: true}) ||
		!strings.HasPrefix(got[1].Source, "/st/clone-b-gha-1") || got[1].Target != "/b" || got[1].ReadOnly {
		t.Fatalf("mounts %+v", got)
	}
	if len(cloneMounts(nil, "/st", "gha-1")) != 0 {
		t.Fatal("mounts without clones")
	}
}

// The runner spec binds the runner's clone by its name.
func TestHubConfigCloneMounts(t *testing.T) {
	c := testConfig(t)
	rh := RunnerHost{Clones: []clonemgr.Volume{{Name: "a", URI: "/pa", MountPath: "/a"}}, StageDir: "/st"}
	p := hubCfg(c, nil, Runtimes[0], rh).Profiles[Profile]
	var s sandbox.Spec
	if err := p.Prepare(bg, hub.Resolved{Name: "gha-1"}, &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.Mounts, sandbox.Mount{Source: "/pa/clones/gha-1", Target: "/a"}) {
		t.Fatalf("mounts %+v", s.Mounts)
	}
}

// A new clone's setup time is recorded; an existing clone's (< 0) or a
// failed one's is not.
func TestCloneVolumeSetup(t *testing.T) {
	d := &fakeDoer{secs: 0.25}
	rec := &promotions{}
	v, _ := cloneVol(t, d, nil, rec)
	_ = v.Prepare("gha-1")
	d.secs = -1
	_ = v.Prepare("gha-1")
	d.secs, d.err = 1, errors.New("x")
	_ = v.Prepare("gha-1")
	if !slices.Equal(rec.got, []string{"data:setup:0.25"}) {
		t.Fatalf("got %q", rec.got)
	}
	v, _ = cloneVol(t, &fakeDoer{secs: 1}, nil, nil)
	if err := v.Prepare("gha-1"); err != nil { // no recorder
		t.Fatal(err)
	}
}
