package main

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/privhelper"
	"github.com/bigbadbyte/runbox/adapters/gha/resources"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/engine"
)

// fakeLister is a scaler's runner list.
type fakeLister struct {
	mu sync.Mutex
	rs []scaler.RunnerInfo
}

func (f *fakeLister) RunnerInfos() []scaler.RunnerInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]scaler.RunnerInfo{}, f.rs...)
}

// fakeResHost answers the root-only reads.
type fakeResHost struct{}

func (fakeResHost) DiskUsage(string) map[string]int64 { return map[string]int64{"/": 4096} }
func (fakeResHost) Nested(string) ([]resources.Nested, error) {
	return nil, nil
}

// resFixture points the cgroup probe and reader at a temp tree holding
// container id's cgroup.
func resFixture(t *testing.T, ids ...string) {
	t.Helper()
	root := t.TempDir()
	probe := filepath.Join(root, "cgroup.controllers")
	_ = os.WriteFile(probe, []byte("cpu memory io\n"), 0o644)
	for _, id := range ids {
		cg := filepath.Join(root, "system.slice", "docker-"+id+".scope")
		_ = os.MkdirAll(cg, 0o755)
		for f, c := range map[string]string{"cpu.stat": "user_usec 2000000\nsystem_usec 0\n", "memory.stat": "anon 1048576\n",
			"memory.peak": "2097152\n", "memory.max": "max\n", "io.stat": "8:0 rbytes=1 wbytes=2\n"} {
			_ = os.WriteFile(filepath.Join(cg, f), []byte(c), 0o644)
		}
	}
	oldProbe, oldReader := cgroupV2Probe, cgroupReader
	cgroupV2Probe, cgroupReader = probe, &resources.Reader{Root: root, Proc: t.TempDir()}
	t.Cleanup(func() { cgroupV2Probe, cgroupReader = oldProbe, oldReader })
}

func scrape(t *testing.T, reg *metrics.Registry, q string) string {
	t.Helper()
	srv := httptest.NewServer(reg.Handler())
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/metrics" + q)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func resResolved(listen string, perRun bool) *config.Resolved {
	res := oneProfile(config.Default())
	res.MetricsListen = listen
	res.Metrics.PerRun = config.PerRunMetrics{Enabled: perRun, TTL: config.Duration{Duration: time.Hour}, MaxRuns: 10}
	return res
}

// Runner series come from the tracked scalers by engine id; the summary
// at removal lands in the job histograms (and per_run); untrack drops the
// runners.
func TestResMetrics(t *testing.T) {
	resFixture(t, "c1")
	e := newEngine()
	e.Put("sandbox-gha.gha-acme-1", nil, true)
	reg := metrics.NewRegistry("1")
	d := testDeps(e)
	m := newResMetrics(resResolved("127.0.0.1:0", true), reg, e, fakeResHost{}, d)
	if m == nil {
		t.Fatal("no resource metrics")
	}
	id := metrics.ID{Profile: "root", ScaleSet: "acme", Driver: "github"}
	ri := scaler.RunnerInfo{Name: "gha-acme-1", Container: "sandbox-gha.gha-acme-1", Busy: true,
		Job: scaler.JobInfo{Repo: "o/r", Workflow: "ci.yml", Job: "test", WorkflowRunID: "77", Event: "push"}}
	l := &fakeLister{rs: []scaler.RunnerInfo{ri, {Name: "gha-acme-2", Container: "gone"}}}
	untrack := m.track(id, l)
	m.c.RefreshDisk()
	out := scrape(t, reg, "?segments=runners")
	if !strings.Contains(out, `runner="gha-acme-1"`) || strings.Contains(out, `runner="gha-acme-2"`) {
		t.Fatalf("runner series:\n%s", out)
	}
	if !strings.Contains(out, `gha_scaleset_runner_disk_used_bytes`) {
		t.Fatalf("no disk series:\n%s", out)
	}
	if p, err := m.lookupPid(context.Background(), "c1"); err != nil || p == 0 {
		t.Fatalf("pid %d %v", p, err)
	}
	l.mu.Lock()
	l.rs = nil
	l.mu.Unlock()
	m.beforeRemove(id)(ri)
	m.beforeRemove(id)(scaler.RunnerInfo{Name: "x", Container: "gone"})
	if out := scrape(t, reg, "?segments=runners"); !strings.Contains(out, `gha_scaleset_job_cpu_seconds_count{`) {
		t.Fatalf("no job summary:\n%s", out)
	}
	if out := scrape(t, reg, "?segments=per_run"); !strings.Contains(out, "job_cpu_seconds") {
		t.Fatalf("no per_run series:\n%s", out)
	}
	m.mu.Lock()
	if len(m.ids) != 0 || len(m.pid) != 0 {
		t.Errorf("caches kept: %v %v", m.ids, m.pid)
	}
	m.mu.Unlock()
	untrack()
	if out := scrape(t, reg, "?segments=runners"); strings.Contains(out, `gha_scaleset_runner_cpu`) {
		t.Fatalf("untracked runners still exported:\n%s", out)
	}
}

// No endpoint or no cgroup v2: none (and a nil resMetrics is inert).
func TestResMetricsOff(t *testing.T) {
	resFixture(t)
	e := newEngine()
	d := testDeps(e)
	if m := newResMetrics(resResolved("", false), metrics.NewRegistry("1"), e, nil, d); m != nil {
		t.Fatal("no listen: want none")
	}
	cgroupV2Probe = filepath.Join(t.TempDir(), "nope")
	var m *resMetrics
	if m = newResMetrics(resResolved("x:1", true), metrics.NewRegistry("1"), e, nil, d); m != nil {
		t.Fatal("no cgroup v2: want none")
	}
	m.track(metrics.ID{}, &fakeLister{})()
	if m.beforeRemove(metrics.ID{}) != nil {
		t.Fatal("hook without metrics")
	}
	m.loop(context.Background())
}

// The loop refreshes until its context ends; without a pid source the
// lookup fails.
func TestResMetricsLoop(t *testing.T) {
	resFixture(t)
	oldD, oldN := diskEvery, nestedEvery
	diskEvery, nestedEvery = time.Millisecond, time.Millisecond
	t.Cleanup(func() { diskEvery, nestedEvery = oldD, oldN })
	e := newEngine()
	m := newResMetrics(resResolved("x:1", false), metrics.NewRegistry("1"), e, nil, testDeps(e))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	m.loop(ctx)
	m.eng = noPider{e}
	if _, err := m.lookupPid(ctx, "c9"); err == nil {
		t.Fatal("pid without a Pider")
	}
	if m.engineID("") != "" || m.engineID("missing") != "" {
		t.Fatal("unknown containers resolved")
	}
}

// noPider hides the fake engine's Pid.
type noPider struct{ engine.Containers }

// The dropped child reads through the helper; root reads directly; a
// child without fd 3 has no host reads.
func TestResHostFor(t *testing.T) {
	d := testDeps(newEngine())
	d.isChild = func() bool { return false }
	if _, ok := resHostFor(d).(*resources.Host); !ok {
		t.Fatal("not dropped: direct reads")
	}
	d.isChild = func() bool { return true }
	d.helper = func() (privhelper.Caller, bool) { return nil, false }
	if resHostFor(d) != nil {
		t.Fatal("no helper: no reads")
	}
	d.helper = func() (privhelper.Caller, bool) { return privhelper.Client{}.C, true }
	if _, ok := resHostFor(d).(privhelper.ResClient); !ok {
		t.Fatal("child: helper reads")
	}
	got := sandboxPrefixes(oneProfile(config.Default()), "")
	if len(got) != 1 || !strings.HasSuffix(got[0], ".") {
		t.Fatalf("prefixes %v", got)
	}
}

// metrics.listen alone starts the root helper; it serves res.* for the
// profiles' containers only.
func TestHelperServesRes(t *testing.T) {
	serve, err := helperServe(resResolved("127.0.0.1:0", false), "/s", deps{}, nil)
	if serve == nil || err != nil {
		t.Fatalf("metrics: want a helper (%v)", err)
	}
	p, ch, err := privhelper.Pair()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serve(p) }()
	conn := privhelper.NewConn(ch)
	if _, err := (privhelper.ResClient{C: conn}).Nested(strings.Repeat("ab", 32)); err == nil || !strings.Contains(err.Error(), "not a runner") {
		t.Fatalf("unknown container: %v", err)
	}
	_ = conn.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
