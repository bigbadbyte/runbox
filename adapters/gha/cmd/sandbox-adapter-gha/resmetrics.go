package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/privhelper"
	"github.com/bigbadbyte/runbox/adapters/gha/resources"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/engine"
)

// Per-runner resource metrics (gha-scaleset resmetrics.go, rfc GHA-008):
// one collector for all profiles, segment "runners" (and "per_run"). The
// cgroup files are world-readable; the runners' Docker and Sysbox data dirs
// (disk use, nested containers) are root's: the dropped child asks the
// root parent (privhelper res.* ops).

// resHost reads a runner's root-only host dirs (resources.Host, or
// privhelper.ResClient in the dropped child).
type resHost interface {
	DiskUsage(id string) map[string]int64
	Nested(id string) ([]resources.Nested, error)
}

// resMetrics wires the collector into the daemon.
type resMetrics struct {
	c   *metrics.RunnerCollector
	eng engine.Containers
	mu  sync.Mutex
	ids map[string]string // container name -> engine id
	pid map[string]int    // engine id -> init pid
}

// Host paths and intervals; variables so tests can point them elsewhere.
var (
	cgroupV2Probe = "/sys/fs/cgroup/cgroup.controllers"
	cgroupReader  = resources.NewReader()
	diskEvery     = 60 * time.Second
	nestedEvery   = 5 * time.Second
)

// resMetricsOn: cgroup v2 on Linux (else the series aren't there).
func resMetricsOn() bool {
	_, err := os.Stat(cgroupV2Probe)
	return goruntime.GOOS == "linux" && err == nil
}

// newResMetrics returns nil without a metrics endpoint or cgroup v2.
func newResMetrics(res *config.Resolved, reg *metrics.Registry, eng engine.Containers, host resHost, d deps) *resMetrics {
	mc := res.Metrics
	if res.MetricsListen == "" {
		return nil
	}
	if !resMetricsOn() {
		if mc.RunLabels || mc.PerRun.Enabled {
			d.log.Warn("metrics.runLabels / metrics.perRun need per-runner metrics (Linux, cgroup v2); ignored here", "os", goruntime.GOOS)
		}
		return nil
	}
	m := &resMetrics{eng: eng, ids: map[string]string{}, pid: map[string]int{}}
	o := metrics.Options{Exemplars: mc.Exemplars, NativeHistograms: mc.NativeHistograms, RunLabels: mc.RunLabels, Namespace: reg.Options().Namespace}
	m.c = metrics.NewRunnerCollector(cgroupReader, m.lookupPid, nil, o)
	m.c.SetLogger(d.log.Info)
	if host != nil {
		m.c.SetDiskUsage(host.DiskUsage)
		m.c.EnableNestedList(host.Nested)
	}
	if mc.PerRun.Enabled {
		path := ""
		if dir := stateDir(d.env, d.mkdir); dir != "" {
			path = filepath.Join(dir, "per-run-metrics.json")
		}
		pr := metrics.NewPerRun(mc.PerRun.TTL.Duration, mc.PerRun.MaxRuns, path, d.log.Warn)
		m.c.EnablePerRun(pr)
		preg := prometheus.NewRegistry()
		preg.MustRegister(pr)
		reg.AddSegment("per_run", preg)
	}
	creg := prometheus.NewRegistry()
	creg.MustRegister(m.c)
	reg.AddSegment("runners", creg)
	return m
}

// resHostFor: the root parent's helper in the dropped child, else this
// process's own reads (they fail quietly without root: no disk series).
func resHostFor(d deps) resHost {
	if d.child() {
		if c, ok := d.openHelper(); ok {
			return privhelper.ResClient{C: c}
		}
		return nil
	}
	return resources.NewHost(cgroupReader)
}

// sandboxPrefixes are every profile's container name prefix (engine
// prefix + owner + "."): the containers the res.* helper ops may read.
func sandboxPrefixes(res *config.Resolved, prefix string) []string {
	if prefix == "" {
		prefix = engine.DefaultPrefix
	}
	out := make([]string, 0, len(res.Profiles))
	for _, p := range res.Profiles {
		out = append(out, prefix+app.NamesOf(p.ID).Owner+".")
	}
	return out
}

// engineID resolves a sandbox's container name to the engine id (cached;
// "" if the container is gone before it was ever seen).
func (m *resMetrics) engineID(name string) string {
	m.mu.Lock()
	id, ok := m.ids[name]
	m.mu.Unlock()
	if ok || name == "" {
		return id
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := m.eng.Inspect(ctx, name)
	if err != nil || st.ID == "" {
		return ""
	}
	m.mu.Lock()
	m.ids[name] = st.ID
	m.mu.Unlock()
	return st.ID
}

// lookupPid is the engine's init pid of a running container (cached).
func (m *resMetrics) lookupPid(ctx context.Context, id string) (int, error) {
	m.mu.Lock()
	p, ok := m.pid[id]
	m.mu.Unlock()
	if ok {
		return p, nil
	}
	ps, isPider := m.eng.(engine.Pider)
	if !isPider {
		return 0, errors.New("the engine has no host pids")
	}
	p, err := ps.Pid(ctx, id)
	if err == nil && p > 0 {
		m.mu.Lock()
		m.pid[id] = p
		m.mu.Unlock()
	}
	return p, err
}

// runnerLister is a profile's scaler (RunnerInfos).
type runnerLister interface{ RunnerInfos() []scaler.RunnerInfo }

// track adds a profile's scaler; untrack removes it.
func (m *resMetrics) track(id metrics.ID, sc runnerLister) (untrack func()) {
	if m == nil {
		return func() {}
	}
	src := scalerSource{id: id, sc: sc, m: m}
	m.c.Add(src)
	return func() { m.c.Remove(src) }
}

// beforeRemove records the per-job summary and forgets the caches.
func (m *resMetrics) beforeRemove(id metrics.ID) scaler.RunnerHook {
	if m == nil {
		return nil
	}
	return func(r scaler.RunnerInfo) {
		snap := m.snapshot(r)
		if snap.Container == "" {
			return
		}
		m.c.Finish(id, snap)
		m.mu.Lock()
		delete(m.ids, r.Container)
		delete(m.pid, snap.Container)
		m.mu.Unlock()
	}
}

// loop refreshes disk use every diskEvery and nested containers every
// nestedEvery until ctx ends.
func (m *resMetrics) loop(ctx context.Context) {
	if m == nil {
		return
	}
	disk := time.NewTicker(diskEvery)
	defer disk.Stop()
	nested := time.NewTicker(nestedEvery)
	defer nested.Stop()
	m.c.RefreshDisk()
	for {
		select {
		case <-ctx.Done():
			return
		case <-disk.C:
			m.c.RefreshDisk()
		case <-nested.C:
			m.c.RefreshNested()
		}
	}
}

func (m *resMetrics) snapshot(r scaler.RunnerInfo) metrics.RunnerSnapshot {
	return metrics.RunnerSnapshot{Name: r.Name, Container: m.engineID(r.Container), Repo: r.Job.Repo, Workflow: r.Job.Workflow,
		Job: r.Job.Job, RunID: r.Job.RunID, WorkflowRunID: r.Job.WorkflowRunID, Event: r.Job.Event, Image: r.Image.Ref,
		ImageVersion: r.Image.Version}
}

// scalerSource is a profile's runners for the collector.
type scalerSource struct {
	id metrics.ID
	sc runnerLister
	m  *resMetrics
}

func (s scalerSource) Profile() metrics.ID { return s.id }

func (s scalerSource) RunnerSnapshots() []metrics.RunnerSnapshot {
	rs := s.sc.RunnerInfos()
	out := make([]metrics.RunnerSnapshot, 0, len(rs))
	for _, r := range rs {
		if snap := s.m.snapshot(r); snap.Container != "" {
			out = append(out, snap)
		}
	}
	return out
}
