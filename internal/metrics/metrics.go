// Package metrics exposes gha-scaleset state in Prometheus format on /metrics.
//
// All per-profile series carry profile="<default|aux name>" and scale_set="<name>".
// A nil *Recorder is valid and records nothing (metrics disabled).
package metrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const ns = "gha_scaleset"

// Recorder holds all metrics. Create with New.
type Recorder struct {
	reg *prometheus.Registry // segment "core"
	// segments: name -> gatherer, selected with /metrics?segments=a,b
	// (default all). "core" = runner/job series, "go" = Go runtime and process.
	segMu    sync.RWMutex // segments are added after Serve (runners, per_run)
	segs     map[string]prometheus.Gatherer
	segOrder []string

	info          *prometheus.GaugeVec
	globalMax     prometheus.Gauge
	globalUsed    prometheus.Gauge
	desired       *prometheus.GaugeVec
	runners       *prometheus.GaugeVec // state=idle|busy
	minRunners    *prometheus.GaugeVec
	maxRunners    *prometheus.GaugeVec
	listenerUp    *prometheus.GaugeVec
	started       *prometheus.CounterVec
	removed       *prometheus.CounterVec // reason
	startFailures *prometheus.CounterVec
	removeFails   *prometheus.CounterVec
	pendingRemove *prometheus.GaugeVec
	jobsStarted   *prometheus.CounterVec
	jobsCompleted *prometheus.CounterVec // result
	acquired      *prometheus.CounterVec
	capDeferred   *prometheus.CounterVec
	volAttach     *prometheus.CounterVec // kind, result=ok|error
	restarts      *prometheus.CounterVec
	startup       *prometheus.HistogramVec // container start -> job started
	jobDuration   *prometheus.HistogramVec // job started -> completed
	queueWait     *prometheus.HistogramVec // job queued -> runner assigned (GitHub timestamps)
	prepPhase     *prometheus.HistogramVec // per prep phase (register, prepare, container, boot, ...)
	prepTotal     *prometheus.HistogramVec // decision to start a runner -> job's first step can run
	// rfc GHA-011
	admDeferred *prometheus.CounterVec   // resource
	admOverdue  *prometheus.CounterVec   // waits beyond maxWait
	admWait     *prometheus.HistogramVec // first deferral -> got room
	allocatable *prometheus.GaugeVec     // resource
	booked      *prometheus.GaugeVec     // resource

	opts Options

	ready atomic.Bool
}

// New creates a Recorder with its own registry (plus Go and process
// collectors). opts: optional; DefaultOptions when omitted.
func New(version string, opts ...Options) *Recorder {
	o := DefaultOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	reg := prometheus.NewRegistry()
	goReg := prometheus.NewRegistry()
	goReg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	f := func(c prometheus.Collector) { reg.MustRegister(c) }
	pl := []string{"profile", "scale_set"}
	durBuckets := []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200, 14400}

	r := &Recorder{reg: reg, segs: map[string]prometheus.Gatherer{"core": reg, "go": goReg}, segOrder: []string{"core", "go"}, opts: o}
	hv := func(h prometheus.HistogramOpts, labels []string) *prometheus.HistogramVec {
		h.Namespace = ns
		return prometheus.NewHistogramVec(o.histOpts(h), labels)
	}
	r.info = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "build_info", Help: "Build info (value is always 1)."}, []string{"version"})
	r.globalMax = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "global_max_runners", Help: "Server-wide runner cap (root maxRunners)."})
	r.globalUsed = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "global_runners", Help: "Runner containers counted against the server-wide cap."})
	r.desired = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "desired_runners", Help: "Target runner count: min(maxRunners, minRunners + assigned jobs)."}, pl)
	r.runners = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "runners", Help: "Runner containers by state."}, append(pl, "state"))
	r.minRunners = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "min_runners", Help: "Configured minRunners."}, pl)
	r.maxRunners = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "max_runners", Help: "Configured maxRunners."}, pl)
	r.listenerUp = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "listener_up", Help: "1 while the profile's GitHub message session is active."}, pl)
	r.started = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "runners_started_total", Help: "Runner containers started."}, pl)
	r.removed = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "runners_removed_total", Help: "Runner containers removed, by reason."}, append(pl, "reason"))
	r.removeFails = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "runner_remove_failures_total", Help: "Failed attempts to remove a runner container (retried; the runner keeps its capacity slot)."}, pl)
	r.pendingRemove = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "runners_pending_removal", Help: "Runners whose container removal failed and is being retried."}, pl)
	r.startFailures = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "runner_start_failures_total", Help: "Failed runner starts (JIT config, volume slot or container start)."}, pl)
	r.jobsStarted = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "jobs_started_total", Help: "Jobs started on this profile's runners."}, pl)
	r.jobsCompleted = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "jobs_completed_total", Help: "Jobs completed, by GitHub result."}, append(pl, "result"))
	r.acquired = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "jobs_acquired_total", Help: "Jobs acquired from GitHub."}, pl)
	r.capDeferred = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "global_cap_deferrals_total", Help: "Runner starts deferred because the server-wide cap was reached."}, pl)
	r.volAttach = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "volume_attach_total", Help: "Per-job volume attachments, by kind and result."}, append(pl, "kind", "result"))
	r.restarts = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "profile_restarts_total", Help: "Profile listener restarts after errors."}, pl)
	r.startup = hv(prometheus.HistogramOpts{Name: "runner_startup_seconds", Help: "Runner container start until its job started.", Buckets: durBuckets}, pl)
	r.jobDuration = hv(prometheus.HistogramOpts{Name: "job_duration_seconds", Help: "Job started until completed.", Buckets: durBuckets}, pl)
	prepBuckets := []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 8, 13, 20, 30, 45, 60, 90, 120, 180, 300}
	r.prepPhase = hv(prometheus.HistogramOpts{Name: "runner_prep_phase_seconds",
		Help:    "Job wait, per phase (sequential, add up to runner_prep_seconds): queue (GitHub), dispatch (GitHub message to the daemon, incl. waiting for a free slot), register, prepare, container (gha-scaleset), boot, config, dockerd (runner image), runner_session (runner login + GitHub assignment), job_fetch (job download), volumes (per-job volumes). Warm runners skip register..dockerd.",
		Buckets: prepBuckets}, append(pl, "phase"))
	r.prepTotal = hv(prometheus.HistogramOpts{Name: "runner_prep_seconds",
		Help: "Job handed to this scale set by GitHub (or queued, when GitHub reports it) until its first step can run: the sum of the prep phases.", Buckets: prepBuckets}, pl)
	r.queueWait = hv(prometheus.HistogramOpts{Name: "job_queue_seconds", Help: "Job queued until a runner was assigned (GitHub timestamps).", Buckets: durBuckets}, pl)
	r.admDeferred = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "admission_deferred_total", Help: "Runner starts deferred because the runner's min didn't fit (rfc GHA-011), by resource: cpus, memory, disk, memAvailable, or reserved (room kept for a waiting profile)."}, append(pl, "resource"))
	r.admOverdue = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "admission_overdue_total", Help: "Waits for room that exceeded runner.resources.maxWait."}, pl)
	r.admWait = hv(prometheus.HistogramOpts{Name: "admission_wait_seconds", Help: "Time a profile waited for room for its runner's min (first deferral until a runner got it).", Buckets: durBuckets}, pl)
	r.allocatable = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "host_allocatable", Help: "What runner mins may book: host.capacity - host.reserve (cpus in cores, memory/disk in bytes)."}, []string{"resource"})
	r.booked = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "host_booked", Help: "Sum of the mins of all runners (all profiles)."}, []string{"resource"})
	for _, c := range []prometheus.Collector{r.admDeferred, r.admOverdue, r.admWait, r.allocatable, r.booked} {
		f(c)
	}
	for _, c := range []prometheus.Collector{r.info, r.globalMax, r.globalUsed, r.desired, r.runners, r.minRunners, r.maxRunners,
		r.listenerUp, r.started, r.removed, r.removeFails, r.pendingRemove, r.startFailures, r.jobsStarted, r.jobsCompleted, r.acquired, r.capDeferred,
		r.volAttach, r.restarts, r.startup, r.jobDuration, r.queueWait, r.prepPhase, r.prepTotal} {
		f(c)
	}
	r.info.WithLabelValues(version).Set(1)
	return r
}

// AddSegment registers an extra metrics segment (e.g. "registry_cache",
// "runners"). Safe while serving; /readyz turns ready only after all
// segments are in (SetReady), so scrapers should gate on it.
func (r *Recorder) AddSegment(name string, g prometheus.Gatherer) {
	if r == nil {
		return
	}
	r.segMu.Lock()
	defer r.segMu.Unlock()
	r.segs[name] = g
	r.segOrder = append(r.segOrder, name)
}

// Segments returns the registered segment names in order.
func (r *Recorder) Segments() []string {
	r.segMu.RLock()
	defer r.segMu.RUnlock()
	return append([]string{}, r.segOrder...)
}

// gatherer returns the gatherers for a ?segments= value ("" = all).
func (r *Recorder) gatherer(q string) (prometheus.Gatherers, error) {
	r.segMu.RLock()
	defer r.segMu.RUnlock()
	if q == "" {
		out := make(prometheus.Gatherers, 0, len(r.segOrder))
		for _, n := range r.segOrder {
			out = append(out, r.segs[n])
		}
		return out, nil
	}
	var out prometheus.Gatherers
	for _, n := range strings.Split(q, ",") {
		n = strings.TrimSpace(n)
		g, ok := r.segs[n]
		if !ok {
			return nil, fmt.Errorf("unknown segment %q (have %s)", n, strings.Join(r.segOrder, ","))
		}
		out = append(out, g)
	}
	return out, nil
}

// Handler serves /metrics[?segments=core,go,registry_cache,runners], /healthz
// (process alive) and /readyz (all profiles passed preflight).
func (r *Recorder) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, req *http.Request) {
		g, err := r.gatherer(req.URL.Query().Get("segments"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// OpenMetrics (only format with exemplars) when the scraper asks for
		// it; protobuf (native histograms) is negotiated by promhttp anyway.
		promhttp.HandlerFor(g, promhttp.HandlerOpts{EnableOpenMetrics: r.opts.Exemplars}).ServeHTTP(w, req)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !r.ready.Load() {
			http.Error(w, "not ready\n", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

// Serve listens on addr until ctx ends. Returns the bound address (for :0).
func (r *Recorder) Serve(ctx context.Context, addr string, log *slog.Logger) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: r.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server", "err", err)
		}
	}()
	return ln.Addr().String(), nil
}

// SetReady marks all profiles as having passed preflight.
func (r *Recorder) SetReady() {
	if r != nil {
		r.ready.Store(true)
	}
}

// SetGlobalMax records the server-wide cap.
func (r *Recorder) SetGlobalMax(n int) {
	if r != nil {
		r.globalMax.Set(float64(n))
	}
}

// SetGlobalUsed records runners counted against the cap.
func (r *Recorder) SetGlobalUsed(n int) {
	if r != nil {
		r.globalUsed.Set(float64(n))
	}
}

// Profile returns a recorder bound to one profile (nil-safe).
func (r *Recorder) Profile(profile, scaleSet string) *Profile {
	if r == nil {
		return nil
	}
	return &Profile{r: r, l: prometheus.Labels{"profile": profile, "scale_set": scaleSet}}
}

// Profile records metrics for one profile. A nil *Profile records nothing.
type Profile struct {
	r *Recorder
	l prometheus.Labels
}

func (p *Profile) with(k, v string) prometheus.Labels {
	out := prometheus.Labels{k: v}
	for a, b := range p.l {
		out[a] = b
	}
	return out
}

// Limits records configured min/max.
func (p *Profile) Limits(min, max int) {
	if p == nil {
		return
	}
	p.r.minRunners.With(p.l).Set(float64(min))
	p.r.maxRunners.With(p.l).Set(float64(max))
}

// ListenerUp records whether the GitHub session is active.
func (p *Profile) ListenerUp(up bool) {
	if p == nil {
		return
	}
	v := 0.0
	if up {
		v = 1
	}
	p.r.listenerUp.With(p.l).Set(v)
}

// Restarted counts a profile restart.
func (p *Profile) Restarted() {
	if p != nil {
		p.r.restarts.With(p.l).Inc()
	}
}

// State records current runner counts and target.
func (p *Profile) State(desired, idle, busy int) {
	if p == nil {
		return
	}
	p.r.desired.With(p.l).Set(float64(desired))
	p.r.runners.With(p.with("state", "idle")).Set(float64(idle))
	p.r.runners.With(p.with("state", "busy")).Set(float64(busy))
}

// RunnerStarted counts a started runner container.
func (p *Profile) RunnerStarted() {
	if p != nil {
		p.r.started.With(p.l).Inc()
	}
}

// RunnerStartFailed counts a failed start.
func (p *Profile) RunnerStartFailed() {
	if p != nil {
		p.r.startFailures.With(p.l).Inc()
	}
}

// RemoveFailed counts one failed removal attempt.
func (p *Profile) RemoveFailed() {
	if p == nil {
		return
	}
	p.r.removeFails.With(p.l).Inc()
}

// PendingRemoval records how many runners wait for a retried removal.
func (p *Profile) PendingRemoval(n int) {
	if p == nil {
		return
	}
	p.r.pendingRemove.With(p.l).Set(float64(n))
}

// RunnerRemoved counts a removal by reason.
func (p *Profile) RunnerRemoved(reason string) {
	if p != nil {
		p.r.removed.With(p.with("reason", reason)).Inc()
	}
}

// JobsAcquired counts acquired jobs.
func (p *Profile) JobsAcquired(n int) {
	if p != nil {
		p.r.acquired.With(p.l).Add(float64(n))
	}
}

// CapDeferred counts a start deferred by the global cap.
func (p *Profile) CapDeferred() {
	if p != nil {
		p.r.capDeferred.With(p.l).Inc()
	}
}

// JobStarted records a job start; startup is container start -> job start.
// Prep records one runner's prep phases and total (seconds).
func (p *Profile) Prep(phases map[string]time.Duration, total time.Duration, run Run) {
	if p == nil {
		return
	}
	for name, d := range phases {
		p.r.opts.observe(p.r.prepPhase.With(withLabel(p.l, "phase", name)), d.Seconds(), run)
	}
	if total > 0 {
		p.r.opts.observe(p.r.prepTotal.With(p.l), total.Seconds(), run)
	}
}

func withLabel(l prometheus.Labels, k, v string) prometheus.Labels {
	out := prometheus.Labels{k: v}
	for a, b := range l {
		out[a] = b
	}
	return out
}

func (p *Profile) JobStarted(startup, queued time.Duration, run Run) {
	if p == nil {
		return
	}
	p.r.jobsStarted.With(p.l).Inc()
	if startup > 0 {
		p.r.opts.observe(p.r.startup.With(p.l), startup.Seconds(), run)
	}
	if queued > 0 {
		p.r.opts.observe(p.r.queueWait.With(p.l), queued.Seconds(), run)
	}
}

// JobCompleted records a completed job and its duration (0 = unknown).
func (p *Profile) JobCompleted(result string, d time.Duration, run Run) {
	if p == nil {
		return
	}
	if result == "" {
		result = "unknown"
	}
	p.r.jobsCompleted.With(p.with("result", result)).Inc()
	if d > 0 {
		p.r.opts.observe(p.r.jobDuration.With(p.l), d.Seconds(), run)
	}
}

// VolumeAttach records a per-job volume attachment.
func (p *Profile) VolumeAttach(kind string, ok bool) {
	if p == nil {
		return
	}
	res := "ok"
	if !ok {
		res = "error"
	}
	l := p.with("kind", kind)
	l["result"] = res
	p.r.volAttach.With(l).Inc()
}

// AdmissionDeferred counts a start deferred for lack of room (rfc GHA-011).
func (p *Profile) AdmissionDeferred(resource string) {
	if p != nil {
		p.r.admDeferred.With(p.with("resource", resource)).Inc()
	}
}

// AdmissionOverdue counts a wait that exceeded maxWait.
func (p *Profile) AdmissionOverdue() {
	if p != nil {
		p.r.admOverdue.With(p.l).Inc()
	}
}

// AdmissionWait records how long a profile waited for room.
func (p *Profile) AdmissionWait(d time.Duration) {
	if p != nil {
		p.r.admWait.With(p.l).Observe(d.Seconds())
	}
}

// SetHostCapacity exports allocatable and booked (cpus cores, memory/disk MiB in, bytes out).
func (r *Recorder) SetHostCapacity(allocCPUs float64, allocMemMB, allocDiskMB int64, bookedCPUs float64, bookedMemMB, bookedDiskMB int64) {
	if r == nil {
		return
	}
	r.allocatable.WithLabelValues("cpus").Set(allocCPUs)
	r.allocatable.WithLabelValues("memory").Set(float64(allocMemMB) * (1 << 20))
	r.allocatable.WithLabelValues("disk").Set(float64(allocDiskMB) * (1 << 20))
	r.booked.WithLabelValues("cpus").Set(bookedCPUs)
	r.booked.WithLabelValues("memory").Set(float64(bookedMemMB) * (1 << 20))
	r.booked.WithLabelValues("disk").Set(float64(bookedDiskMB) * (1 << 20))
}
