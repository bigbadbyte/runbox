package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/resources"
)

// RunnerSource lists the runners of one profile (scaler.Scaler adapter).
type RunnerSource interface {
	Profile() (profile, scaleSet string)
	RunnerSnapshots() []RunnerSnapshot
}

// RunnerSnapshot identifies one runner container and its job.
type RunnerSnapshot struct {
	Name, Container, Repo, Workflow, Job, RunID string
	WorkflowRunID, Event                        string // rfc GHA-013
	Pid                                         int
}

// RunnerCollector exports per-runner resource series (segment "runners",
// rfc GHA-008) and per-job summaries observed when a runner is removed.
type RunnerCollector struct {
	r       *resources.Reader
	pid     func(ctx context.Context, id string) (int, error)
	diskDir func(id string) []DiskDir

	mu      sync.Mutex
	sources []RunnerSource
	disk    map[string]map[string]float64 // container -> mount -> bytes (cached)
	// last sample per runner container: the job summary uses it when the
	// container (and its cgroup) is already gone at removal time, which is
	// the normal case (the runner exits after its job).
	last map[string]*resources.Sample

	cpu, throttled, cpuLimit, pressure, mem, memPeak, memLimit, oom, ioBytes, ioOps,
	netBytes, netPackets, netErrors, diskUsed, info *prometheus.Desc

	jobCPU, jobMemPeak, jobIO, jobNet, jobDisk *prometheus.HistogramVec

	nested *nestedTracker // rfc GHA-012; nil = off
	nd     nestedDescs

	perRun *PerRun // rfc GHA-013; nil = off
	opts   Options
	log    func(msg string, args ...any)
}

// runLabelNames are added to every runner series with Options.RunLabels.
var runLabelNames = []string{"workflow_run_id", "job_id", "event"}

// SetLogger sets where the per-job summary line goes (default: nowhere).
func (c *RunnerCollector) SetLogger(log func(msg string, args ...any)) {
	if log != nil {
		c.log = log
	}
}

// EnablePerRun also records every job summary per workflow run into p
// (families gha_scaleset_run_job_*, same buckets as gha_scaleset_job_*).
// p is a collector of its own: register it (segment "per_run").
func (c *RunnerCollector) EnablePerRun(p *PerRun) {
	jl := []string{"profile", "scale_set", "repo", "workflow", "job", "job_mode"}
	cl := append(append([]string{}, jl...), "role", "image")
	cpuB, bytesB := prometheus.ExponentialBuckets(1, 4, 10), prometheus.ExponentialBuckets(16<<20, 4, 9)
	p.family("job_cpu_seconds", "CPU seconds used per job.", jl, cpuB)
	p.family("job_memory_peak_bytes", "Peak memory per job.", jl, bytesB)
	p.family("job_io_bytes", "Block I/O bytes per job.", append(append([]string{}, jl...), "op"), bytesB)
	p.family("job_network_bytes", "Network bytes per job.", append(append([]string{}, jl...), "direction"), bytesB)
	p.family("job_disk_used_bytes", "Disk used by the runner at job end.", jl, bytesB)
	p.family("job_container_cpu_seconds", "CPU seconds per nested container and job.", cl, cpuB)
	p.family("job_container_memory_peak_bytes", "Peak memory per nested container and job.", cl, bytesB)
	p.mu.Lock()
	p.opts = c.opts
	p.mu.Unlock()
	c.perRun = p
}

// EnableNested turns on per-nested-container metrics; dockerDir returns a
// runner's private Docker data dir on the host.
func (c *RunnerCollector) EnableNested(dockerDir func(runnerID string) string) {
	c.nested = newNestedTracker(c.r, dockerDir)
}

// DiskDir is a host directory holding part of a runner's disk usage.
type DiskDir struct {
	Mount string // label: "/" (writable layer) or "/var/lib/docker" (its own docker)
	Path  string
}

// NewRunnerCollector creates the collector. pid resolves a container's init
// pid (network counters); diskDirs lists host dirs per container.
// opts: optional, DefaultOptions when omitted.
func NewRunnerCollector(r *resources.Reader, pid func(context.Context, string) (int, error), diskDirs func(string) []DiskDir, opts ...Options) *RunnerCollector {
	o := DefaultOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	base := []string{"profile", "scale_set", "runner", "repo", "workflow", "job"}
	l := base // runner series
	if o.RunLabels {
		l = append(append([]string{}, base...), runLabelNames...)
	}
	jl0 := []string{"profile", "scale_set", "repo", "workflow", "job"}
	d := func(name, help string, extra ...string) *prometheus.Desc {
		return prometheus.NewDesc(prometheus.BuildFQName(ns, "runner", name), help, append(append([]string{}, l...), extra...), nil)
	}
	jl := []string{"profile", "scale_set", "repo", "workflow", "job", "job_mode"}
	h := func(name, help string, buckets []float64, extra ...string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(o.histOpts(prometheus.HistogramOpts{Namespace: ns, Subsystem: "job", Name: name, Help: help, Buckets: buckets}),
			append(append([]string{}, jl...), extra...))
	}
	bytesB := prometheus.ExponentialBuckets(16<<20, 4, 9) // 16 MiB .. 1 TiB
	return &RunnerCollector{
		r: r, pid: pid, diskDir: diskDirs, disk: map[string]map[string]float64{}, last: map[string]*resources.Sample{}, opts: o, log: func(string, ...any) {},
		cpu:        d("cpu_seconds_total", "CPU time used by the runner container (cgroup).", "mode"),
		throttled:  d("cpu_throttled_seconds_total", "Time the runner was throttled by its CPU limit."),
		cpuLimit:   d("cpu_limit_cores", "CPU limit (0 = unlimited)."),
		pressure:   d("pressure_seconds_total", "Pressure stall time (PSI) per resource; the per-container stand-in for idle/iowait.", "resource", "kind"),
		mem:        d("memory_bytes", "Memory by type (anon is the RSS-like part).", "type"),
		memPeak:    d("memory_peak_bytes", "Peak memory usage."),
		memLimit:   d("memory_limit_bytes", "Memory limit (0 = unlimited)."),
		oom:        d("oom_kills_total", "Processes killed by the OOM killer inside the runner."),
		ioBytes:    d("io_bytes_total", "Block I/O bytes.", "device", "op"),
		ioOps:      d("io_ops_total", "Block I/O operations.", "device", "op"),
		netBytes:   d("network_bytes_total", "Network bytes (all interfaces except lo).", "direction"),
		netPackets: d("network_packets_total", "Network packets.", "direction"),
		netErrors:  d("network_errors_total", "Network errors.", "direction"),
		diskUsed:   d("disk_used_bytes", "Disk used by the runner (writable layer, its own Docker data); refreshed every 60s.", "mount"),
		info: prometheus.NewDesc(prometheus.BuildFQName(ns, "runner", "job_info"), "1 for the job a runner is running (absent while the runner is idle); workflow_run_id: the number in /actions/runs/<id>; event: what triggered the run; job_id: GitHub's job id (run_id: same, deprecated); job_mode: container (the job runs in a `container:` image) or host (on the runner itself).",
			append(append([]string{}, base...), "run_id", "job_mode", "workflow_run_id", "event", "job_id"), nil),
		jobCPU:     h("cpu_seconds", "CPU seconds used per job.", prometheus.ExponentialBuckets(1, 4, 10)),
		jobMemPeak: h("memory_peak_bytes", "Peak memory per job.", bytesB),
		jobIO:      h("io_bytes", "Block I/O bytes per job.", bytesB, "op"),
		jobNet:     h("network_bytes", "Network bytes per job.", bytesB, "direction"),
		jobDisk:    h("disk_used_bytes", "Disk used by the runner at job end.", bytesB),
		nd:         newNestedDescs(l, jl0, o),
	}
}

// Add registers a profile's runner source.
func (c *RunnerCollector) Add(src RunnerSource) {
	c.mu.Lock()
	c.sources = append(c.sources, src)
	c.mu.Unlock()
}

func (c *RunnerCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.cpu, c.throttled, c.cpuLimit, c.pressure, c.mem, c.memPeak, c.memLimit, c.oom,
		c.ioBytes, c.ioOps, c.netBytes, c.netPackets, c.netErrors, c.diskUsed, c.info} {
		ch <- d
	}
	for _, h := range []*prometheus.HistogramVec{c.jobCPU, c.jobMemPeak, c.jobIO, c.jobNet, c.jobDisk, c.nd.jobCPU, c.nd.jobMemPeak} {
		h.Describe(ch)
	}
	for _, d := range []*prometheus.Desc{c.nd.cpu, c.nd.mem, c.nd.memPeak, c.nd.io, c.nd.pressure} {
		ch <- d
	}
}

func (c *RunnerCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	srcs := append([]RunnerSource{}, c.sources...)
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	live := map[string]bool{}
	for _, src := range srcs {
		prof, set := src.Profile()
		for _, r := range src.RunnerSnapshots() {
			pid := r.Pid
			if pid == 0 && c.pid != nil {
				pid, _ = c.pid(ctx, r.Container)
			}
			s, err := c.r.Read(c.r.CgroupDir(r.Container), pid)
			if err != nil {
				continue // container gone or not started yet
			}
			c.mu.Lock()
			c.last[r.Container] = s
			c.mu.Unlock()
			live[r.Container] = true
			lv := []string{prof, set, r.Name, r.Repo, r.Workflow, r.Job}
			info := append(append([]string{}, lv...), r.RunID)
			if c.opts.RunLabels {
				lv = append(lv, r.WorkflowRunID, r.RunID, r.Event)
			}
			g := func(d *prometheus.Desc, t prometheus.ValueType, v float64, extra ...string) {
				ch <- prometheus.MustNewConstMetric(d, t, v, append(append([]string{}, lv...), extra...)...)
			}
			rn := c.nested.refresh(r.Container)
			mode := rn.mode()
			for _, ns := range rn.samples(false) {
				cl := append(append([]string{}, lv...), mode, ns.n.Name, ns.n.Image, ns.n.Role, ns.n.Service)
				ng := func(d *prometheus.Desc, t prometheus.ValueType, v float64, extra ...string) {
					ch <- prometheus.MustNewConstMetric(d, t, v, append(append([]string{}, cl...), extra...)...)
				}
				ng(c.nd.cpu, prometheus.CounterValue, ns.cpuUser, "user")
				ng(c.nd.cpu, prometheus.CounterValue, ns.cpuSys, "system")
				ng(c.nd.mem, prometheus.GaugeValue, ns.anon, "anon")
				ng(c.nd.mem, prometheus.GaugeValue, ns.file, "file")
				ng(c.nd.memPeak, prometheus.GaugeValue, ns.peak)
				ng(c.nd.io, prometheus.CounterValue, ns.ioRead, "read")
				ng(c.nd.io, prometheus.CounterValue, ns.ioWrite, "write")
				for res, kinds := range ns.pressure {
					for k, v := range kinds {
						ng(c.nd.pressure, prometheus.CounterValue, v, res, k)
					}
				}
			}
			g(c.cpu, prometheus.CounterValue, s.CPUUserSec, "user")
			g(c.cpu, prometheus.CounterValue, s.CPUSystemSec, "system")
			g(c.throttled, prometheus.CounterValue, s.CPUThrottledSec)
			g(c.cpuLimit, prometheus.GaugeValue, s.CPULimitCores)
			for res, kinds := range s.Pressure {
				for k, v := range kinds {
					g(c.pressure, prometheus.CounterValue, v, res, k)
				}
			}
			for t, v := range s.Memory {
				g(c.mem, prometheus.GaugeValue, v, t)
			}
			g(c.memPeak, prometheus.GaugeValue, s.MemPeak)
			g(c.memLimit, prometheus.GaugeValue, s.MemLimit)
			g(c.oom, prometheus.CounterValue, s.OOMKills)
			for dev, ops := range s.IOBytes {
				for op, v := range ops {
					g(c.ioBytes, prometheus.CounterValue, v, dev, op)
				}
			}
			for dev, ops := range s.IOOps {
				for op, v := range ops {
					g(c.ioOps, prometheus.CounterValue, v, dev, op)
				}
			}
			for dir, v := range s.NetBytes {
				g(c.netBytes, prometheus.CounterValue, v, dir)
			}
			for dir, v := range s.NetPackets {
				g(c.netPackets, prometheus.CounterValue, v, dir)
			}
			for dir, v := range s.NetErrors {
				g(c.netErrors, prometheus.CounterValue, v, dir)
			}
			c.mu.Lock()
			for m, v := range c.disk[r.Container] {
				g(c.diskUsed, prometheus.GaugeValue, v, m)
			}
			c.mu.Unlock()
			if r.Repo != "" || r.Job != "" {
				ch <- prometheus.MustNewConstMetric(c.info, prometheus.GaugeValue, 1, append(info, mode, r.WorkflowRunID, r.Event, r.RunID)...)
			}
		}
	}
	c.nested.prune(live)
	for _, h := range []*prometheus.HistogramVec{c.jobCPU, c.jobMemPeak, c.jobIO, c.jobNet, c.jobDisk, c.nd.jobCPU, c.nd.jobMemPeak} {
		h.Collect(ch)
	}
}

// RefreshNested samples every runner's nested containers and the runner's
// own cgroup (call every few seconds, independent of scrapes, so
// short-lived containers and runners that exit before removal still end up
// in the per-job histograms; rfc GHA-012).
func (c *RunnerCollector) RefreshNested() {
	if c.nested == nil {
		return
	}
	c.mu.Lock()
	srcs := append([]RunnerSource{}, c.sources...)
	c.mu.Unlock()
	for _, src := range srcs {
		for _, r := range src.RunnerSnapshots() {
			if r.Repo != "" || r.Job != "" { // only while a job runs
				c.nested.refresh(r.Container)
				// runner totals too: the summary at removal needs a recent
				// sample if the container exits before the daemon removes it
				if s, err := c.r.Read(c.r.CgroupDir(r.Container), 0); err == nil {
					c.mu.Lock()
					if old := c.last[r.Container]; old != nil {
						s.NetBytes, s.NetPackets, s.NetErrors = old.NetBytes, old.NetPackets, old.NetErrors // netns read only on scrapes
					}
					c.last[r.Container] = s
					c.mu.Unlock()
				}
			}
		}
	}
}

// RefreshDisk walks each live runner's disk dirs (call every ~60s); dirs of
// runners no longer listed are dropped.
func (c *RunnerCollector) RefreshDisk() {
	if c.diskDir == nil {
		return
	}
	c.mu.Lock()
	srcs := append([]RunnerSource{}, c.sources...)
	c.mu.Unlock()
	live := map[string]map[string]float64{}
	for _, src := range srcs {
		for _, r := range src.RunnerSnapshots() {
			m := map[string]float64{}
			for _, d := range c.diskDir(r.Container) {
				if n, err := resources.DirSize(d.Path); err == nil {
					m[d.Mount] = float64(n)
				}
			}
			live[r.Container] = m
		}
	}
	c.mu.Lock()
	c.disk = live
	c.mu.Unlock()
}

// Finish records a runner's per-job summary from its final sample. Call
// right before the container is removed. Runners that never ran a job are
// skipped.
func (c *RunnerCollector) Finish(profile, scaleSet string, r RunnerSnapshot) {
	if r.Repo == "" && r.Job == "" {
		return
	}
	pid := r.Pid
	if pid == 0 && c.pid != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		pid, _ = c.pid(ctx, r.Container)
		cancel()
	}
	s, err := c.r.Read(c.r.CgroupDir(r.Container), pid)
	c.mu.Lock()
	if err != nil {
		s = c.last[r.Container] // container already exited: last periodic sample
	}
	delete(c.last, r.Container)
	c.mu.Unlock()
	if s == nil {
		c.nested.forget(r.Container)
		return
	}
	var runObs []PerRunObs
	run := Run{WorkflowRunID: r.WorkflowRunID, Runner: r.Name, Event: r.Event}
	observe := func(h *prometheus.HistogramVec, fam string, v float64, labels ...string) {
		c.opts.observe(h.WithLabelValues(labels...), v, run)
		if c.perRun != nil {
			runObs = append(runObs, PerRunObs{Family: fam, Labels: labels, Value: v})
		}
	}
	defer func() { c.perRun.add(r.WorkflowRunID, r.Event, runObs) }()
	rn := c.nested.refresh(r.Container)
	mode := rn.mode()
	for _, ns := range rn.samples(true) { // incl. containers that already ended
		jl := []string{profile, scaleSet, r.Repo, r.Workflow, r.Job, mode, ns.n.Role, ns.n.Image}
		observe(c.nd.jobCPU, "job_container_cpu_seconds", ns.cpuUser+ns.cpuSys, jl...)
		observe(c.nd.jobMemPeak, "job_container_memory_peak_bytes", ns.peak, jl...)
	}
	c.nested.forget(r.Container)
	lv := []string{profile, scaleSet, r.Repo, r.Workflow, r.Job, mode}
	with := func(extra string) []string { return append(append([]string{}, lv...), extra) }
	observe(c.jobCPU, "job_cpu_seconds", s.CPUUserSec+s.CPUSystemSec, lv...)
	observe(c.jobMemPeak, "job_memory_peak_bytes", s.MemPeak, lv...)
	var rd, wr float64
	for _, ops := range s.IOBytes {
		rd += ops["read"]
		wr += ops["write"]
	}
	observe(c.jobIO, "job_io_bytes", rd, with("read")...)
	observe(c.jobIO, "job_io_bytes", wr, with("write")...)
	observe(c.jobNet, "job_network_bytes", s.NetBytes["rx"], with("rx")...)
	observe(c.jobNet, "job_network_bytes", s.NetBytes["tx"], with("tx")...)
	var disk float64
	if c.diskDir != nil {
		for _, d := range c.diskDir(r.Container) {
			if n, err := resources.DirSize(d.Path); err == nil {
				disk += float64(n)
			}
		}
	}
	observe(c.jobDisk, "job_disk_used_bytes", disk, lv...)
	c.log("job summary", "run", r.WorkflowRunID, "event", r.Event, "repo", r.Repo, "workflow", r.Workflow, "job", r.Job,
		"runner", r.Name, "job_mode", mode, "cpu_s", round2(s.CPUUserSec+s.CPUSystemSec), "mem_peak", int64(s.MemPeak),
		"io_read", int64(rd), "io_write", int64(wr), "net_rx", int64(s.NetBytes["rx"]), "net_tx", int64(s.NetBytes["tx"]), "disk", int64(disk))
}

func round2(v float64) float64 { return float64(int64(v*100+0.5)) / 100 }
