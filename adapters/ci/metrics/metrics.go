// Package metrics exports the adapter's Prometheus metrics under
// gha-scaleset's names and labels (gha_scaleset_*, labels profile,
// scale_set, driver), so its dashboards and alerts keep working. Only the
// series the adapter can know are exported (RFC 061).
package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/bigbadbyte/runbox/adapters/ci/scaler"
)

// RootProfile is gha-scaleset's profile label for a single-config
// deployment ("root"), which is what the adapter is.
const RootProfile = "root"

// ID names the scale set in every series.
type ID struct{ Profile, ScaleSet, Driver string }

func (id ID) labels() prometheus.Labels {
	return prometheus.Labels{"profile": id.Profile, "scale_set": id.ScaleSet, "driver": id.Driver}
}

var durBuckets = []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200, 14400}

// Registry holds the series of every profile's scale set and serves
// /metrics, /healthz and /readyz (one listener for all profiles).
type Registry struct {
	reg           promRegistry
	v             vecs
	dnsFirewallOK *prometheus.GaugeVec // no labels, as in gha-scaleset; absent until checked
	d             daemon
	h             host
	opts          Options
	segments
	mu   sync.Mutex
	recs []*Recorder
}

// vecs are the per-scale-set series, uncurried.
type vecs struct {
	started, startFail, admOverdue, removed, removeFail *prometheus.CounterVec
	jobsStarted, jobsDone                               *prometheus.CounterVec
	desired, minR, maxR, listen                         *prometheus.GaugeVec
	runners, pending, advertised                        *prometheus.GaugeVec
	vol                                                 volumeVecs
	jobs                                                jobVecs
	adm                                                 admVecs
	state                                               stateVecs
	clone                                               cloneEvents
}

// Recorder implements scaler.Recorder for one scale set: the registry's
// series curried with its labels.
type Recorder struct {
	r                              *Registry
	started, startFail, admOverdue prometheus.Counter
	removed                        *prometheus.CounterVec
	removeFail, jobsStarted        prometheus.Counter
	jobsDone                       *prometheus.CounterVec
	desired, minR, maxR, listen    prometheus.Gauge
	runners, pending, advertised   *prometheus.GaugeVec
	vol                            volumes
	jobs                           jobs
	adm                            adm
	state                          state
	opts                           Options
	ready                          atomic.Bool
}

var _ scaler.Recorder = (*Recorder)(nil)
var _ scaler.OverdueRecorder = (*Recorder)(nil)

// Options are r's options (segment collectors share its namespace).
func (r *Registry) Options() Options { return r.opts }

// NewRegistry registers the series (no scale set yet). opts: optional;
// DefaultOptions when omitted.
func NewRegistry(version string, opts ...Options) *Registry {
	return newRegistry(version, optionsOf(opts), prometheus.NewRegistry())
}

// promRegistry is where the core series register (a *prometheus.Registry;
// tests record what is registered).
type promRegistry interface {
	prometheus.Registerer
	prometheus.Gatherer
}

func newRegistry(version string, o Options, reg promRegistry) *Registry {
	goReg := prometheus.NewRegistry()
	goReg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	f := factory{reg: reg, opts: o}
	info := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: o.ns(), Name: "build_info", Help: "Build info (value is always 1)."},
		[]string{"version"})
	reg.MustRegister(info)
	info.WithLabelValues(version).Set(1)
	r := &Registry{reg: reg, opts: o, segments: newSegments(reg, goReg), v: vecs{
		started:     f.counterVec("runners_started_total", "Runner containers started."),
		startFail:   f.counterVec("runner_start_failures_total", "Failed runner starts (JIT config, volume slot or container start)."),
		removed:     f.counterVec("runners_removed_total", "Runner containers removed, by reason.", "reason"),
		removeFail:  f.counterVec("runner_remove_failures_total", "Failed attempts to remove a runner container (retried; the runner keeps its capacity slot)."),
		admOverdue:  f.counterVec("admission_overdue_total", "Waits for room that exceeded runner.resources.maxWait."),
		jobsStarted: f.counterVec("jobs_started_total", "Jobs started on this profile's runners."),
		jobsDone:    f.counterVec("jobs_completed_total", "Jobs completed, by GitHub result.", "result"),
		desired:     f.gaugeVec("desired_runners", "Target runner count: min(maxRunners, minRunners + assigned jobs)."),
		minR:        f.gaugeVec("min_runners", "Configured minRunners."),
		maxR:        f.gaugeVec("max_runners", "Configured maxRunners."),
		listen:      f.gaugeVec("listener_up", "1 while the profile's GitHub message session is active."),
		runners:     f.gaugeVec("runners", "Runner containers by state.", "state"),
		pending:     f.gaugeVec("runners_pending_removal", "Runners whose container removal failed and is being retried."),
		advertised: f.gaugeVec("advertised_capacity", "Jobs this profile tells the CI system it can take, sent on every poll. "+
			"With runner.resources.advertise: admittable, its runners plus how many more of its min fit on the host now (rfc GHA-041); "+
			"otherwise absent (maxRunners is sent)."),
		vol: newVolumeVecs(f), jobs: newJobVecs(f), adm: newAdmVecs(f), state: newStateVecs(f),
		clone: newCloneEvents(f),
	}}
	r.dnsFirewallOK = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: o.ns(), Name: "dns_firewall_ok",
		Help: "1 while the runner firewall lets runners reach the DNS forwarder (checked every dns.checkInterval; " +
			"0: another daemon on the runner network rewrote it, rfc GHA-015). Absent while unchecked."}, nil)
	reg.MustRegister(r.dnsFirewallOK)
	r.d = newDaemon(f)
	r.h = newHost(f)
	return r
}

// Profile is the recorder of one scale set (one per profile).
func (g *Registry) Profile(id ID) *Recorder {
	l := id.labels()
	v := g.v
	r := &Recorder{r: g,
		started: v.started.With(l), startFail: v.startFail.With(l), admOverdue: v.admOverdue.With(l),
		removed: v.removed.MustCurryWith(l), removeFail: v.removeFail.With(l), jobsStarted: v.jobsStarted.With(l),
		jobsDone: v.jobsDone.MustCurryWith(l), jobs: v.jobs.curry(l), adm: v.adm.curry(l), state: v.state.curry(l), opts: g.opts,
		desired: v.desired.With(l), minR: v.minR.With(l), maxR: v.maxR.With(l), listen: v.listen.With(l),
		runners: v.runners.MustCurryWith(l), pending: v.pending.MustCurryWith(l), advertised: v.advertised.MustCurryWith(l),
		vol: v.vol.curry(l),
	}
	g.mu.Lock()
	g.recs = append(g.recs, r)
	g.mu.Unlock()
	return r
}

// Forget drops r from readiness (a removed profile); its series stay until
// the process restarts, as gha-scaleset's.
func (g *Registry) Forget(r *Recorder) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, x := range g.recs {
		if x == r {
			g.recs = append(g.recs[:i], g.recs[i+1:]...)
			return
		}
	}
}

// New registers the series for one scale set on a registry of its own.
func New(version string, id ID) *Recorder { return NewRegistry(version).Profile(id) }

// Registry is the registry r records into.
func (r *Recorder) Registry() *Registry { return r.r }

// factory registers series with the scale set's label names.
type factory struct {
	reg  prometheus.Registerer
	opts Options
}

func (f factory) counterVec(name, help string, extra ...string) *prometheus.CounterVec {
	v := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: f.opts.ns(), Name: name, Help: help}, labelNames(extra))
	f.reg.MustRegister(v)
	return v
}

func (f factory) gaugeVec(name, help string, extra ...string) *prometheus.GaugeVec {
	v := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: f.opts.ns(), Name: name, Help: help}, labelNames(extra))
	f.reg.MustRegister(v)
	return v
}

func labelNames(extra []string) []string {
	return append([]string{"profile", "scale_set", "driver"}, extra...)
}

// SetDNSFirewallOK records the DNS forwarder firewall check (rfc GHA-018).
func (g *Registry) SetDNSFirewallOK(ok bool) { g.dnsFirewallOK.WithLabelValues().Set(b2f(ok)) }

// SetDNSFirewallOK records it on r's registry.
func (r *Recorder) SetDNSFirewallOK(ok bool) { r.r.SetDNSFirewallOK(ok) }

// RunnerStarted implements scaler.Recorder.
func (r *Recorder) RunnerStarted() { r.started.Inc() }

// RunnerStartFailed implements scaler.Recorder.
func (r *Recorder) RunnerStartFailed() { r.startFail.Inc() }

// AdmissionOverdue implements scaler.OverdueRecorder.
func (r *Recorder) AdmissionOverdue() { r.admOverdue.Inc() }

// RunnerRemoved implements scaler.Recorder.
func (r *Recorder) RunnerRemoved(reason string) { r.removed.WithLabelValues(reason).Inc() }

// RunnerRemoveFailed implements scaler.Recorder.
func (r *Recorder) RunnerRemoveFailed() { r.removeFail.Inc() }

// JobStarted implements scaler.Recorder.
func (r *Recorder) JobStarted() { r.jobsStarted.Inc() }

// Observe sets the gauges from the scaler's state.
func (r *Recorder) Observe(st scaler.Stats) {
	r.desired.Set(float64(st.Desired))
	r.minR.Set(float64(st.Min))
	r.maxR.Set(float64(st.Max))
	r.runners.WithLabelValues("idle").Set(float64(st.Idle))
	r.runners.WithLabelValues("busy").Set(float64(st.Busy))
	r.pending.With(nil).Set(float64(st.Pending))
	r.listen.Set(b2f(st.Online))
	if st.Advertised > 0 {
		r.advertised.With(nil).Set(float64(st.Advertised))
	}
	r.observeState(st)
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// SetReady marks r's scale set ready (after preflight and adoption).
func (r *Recorder) SetReady() { r.ready.Store(true) }

// Ready: every profile's scale set is ready (and there is one).
func (g *Registry) Ready() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.recs {
		if !r.ready.Load() {
			return false
		}
	}
	return len(g.recs) > 0
}

// Handler serves r's registry.
func (r *Recorder) Handler() http.Handler { return r.r.Handler() }

// Serve serves r's registry.
func (r *Recorder) Serve(ctx context.Context, addr string, log *slog.Logger) (string, error) {
	return r.r.Serve(ctx, addr, log)
}

// Handler serves /metrics[?segments=core,go,...], /healthz (process alive) and /readyz (200
// once every profile is ready).
func (r *Registry) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, req *http.Request) {
		g, err := r.gatherer(req.URL.Query().Get("segments"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// OpenMetrics (the only format with exemplars) when the scraper asks
		// for it; protobuf (native histograms) is negotiated by promhttp anyway.
		promhttp.HandlerFor(r.opts.withLegacy(g), promhttp.HandlerOpts{EnableOpenMetrics: r.opts.Exemplars}).ServeHTTP(w, req)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !r.Ready() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready\n"))
	})
	return mux
}

// Serve listens on addr and serves Handler until ctx ends; it returns the
// bound address (addr may use port 0).
func (r *Registry) Serve(ctx context.Context, addr string, log *slog.Logger) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: r.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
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
