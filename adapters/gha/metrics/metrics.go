// Package metrics exports the adapter's Prometheus metrics under
// gha-scaleset's names and labels (gha_scaleset_*, labels profile,
// scale_set, driver), so its dashboards and alerts keep working. Only the
// series the adapter can know are exported (RFC 061: no prep phases, no
// registry cache).
package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

const ns = "gha_scaleset"

// RootProfile is gha-scaleset's profile label for a single-config
// deployment ("root"), which is what the adapter is.
const RootProfile = "root"

// ID names the scale set in every series.
type ID struct{ Profile, ScaleSet, Driver string }

func (id ID) labels() prometheus.Labels {
	return prometheus.Labels{"profile": id.Profile, "scale_set": id.ScaleSet, "driver": id.Driver}
}

var durBuckets = []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200, 14400}

// Recorder implements scaler.Recorder and serves /metrics, /healthz and
// /readyz.
type Recorder struct {
	reg                            *prometheus.Registry
	started, startFail, admOverdue prometheus.Counter
	removed                        *prometheus.CounterVec
	removeFail, jobsStarted        prometheus.Counter
	jobsDone                       *prometheus.CounterVec
	jobDur                         prometheus.Observer
	desired, minR, maxR, listen    prometheus.Gauge
	runners, pending, advertised   *prometheus.GaugeVec
	dnsFirewallOK                  *prometheus.GaugeVec // no labels, as in gha-scaleset; absent until checked
	vol                            volumes
	ready                          atomic.Bool
}

var _ scaler.Recorder = (*Recorder)(nil)
var _ scaler.OverdueRecorder = (*Recorder)(nil)

// New registers the series for one scale set.
func New(version string, id ID) *Recorder {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	f := factory{reg: reg, id: id}
	info := f.gaugeVec("build_info", "Build information (always 1).", "version")
	info.WithLabelValues(version).Set(1)
	r := &Recorder{
		reg:         reg,
		started:     f.counter("runners_started_total", "Runner containers started."),
		startFail:   f.counter("runner_start_failures_total", "Runner starts that failed (registration, admission or create)."),
		removed:     f.counterVec("runners_removed_total", "Runner containers removed, by reason.", "reason"),
		removeFail:  f.counter("runner_remove_failures_total", "Runner removals that failed (retried)."),
		admOverdue:  f.counter("admission_overdue_total", "Waits for room that exceeded runner.timeouts.admission."),
		jobsStarted: f.counter("jobs_started_total", "Jobs started on runners of this scale set."),
		jobsDone:    f.counterVec("jobs_completed_total", "Jobs completed, by result.", "result"),
		desired:     f.gauge("desired_runners", "Runners the scaler aims for: min(max, min + demand)."),
		minR:        f.gauge("min_runners", "Configured minRunners."),
		maxR:        f.gauge("max_runners", "Configured maxRunners."),
		listen:      f.gauge("listener_up", "1 while the CI session is open."),
		runners:     f.gaugeVec("runners", "Tracked runners by state.", "state"),
		pending:     f.gaugeVec("runners_pending_removal", "Runners whose removal failed and is retried."),
		advertised: f.gaugeVec("advertised_capacity", "Jobs this scale set tells GitHub it can take, sent on every poll. "+
			"With runner.resources.advertise: admittable, its runners plus how many more of its min fit on the host now; otherwise absent (maxRunners is sent)."),
	}
	r.vol = newVolumes(f)
	r.dnsFirewallOK = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "dns_firewall_ok",
		Help: "1 while the runner firewall lets runners reach the DNS forwarder (checked every dns.checkInterval; " +
			"0: another daemon on the runner network rewrote it, rfc GHA-015). Absent while unchecked."}, nil)
	reg.MustRegister(r.dnsFirewallOK)
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Subsystem: "job", Name: "duration_seconds",
		Help: "Job run time (started -> completed).", Buckets: durBuckets}, []string{"profile", "scale_set", "driver"})
	reg.MustRegister(h)
	r.jobDur = h.With(id.labels())
	return r
}

// factory makes series curried with the scale set's labels.
type factory struct {
	reg *prometheus.Registry
	id  ID
}

func (f factory) counter(name, help string) prometheus.Counter {
	return f.counterVec(name, help).With(nil)
}

func (f factory) counterVec(name, help string, extra ...string) *prometheus.CounterVec {
	v := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: name, Help: help}, labelNames(extra))
	f.reg.MustRegister(v)
	return v.MustCurryWith(f.id.labels())
}

func (f factory) gauge(name, help string) prometheus.Gauge { return f.gaugeVec(name, help).With(nil) }

func (f factory) gaugeVec(name, help string, extra ...string) *prometheus.GaugeVec {
	v := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: name, Help: help}, labelNames(extra))
	f.reg.MustRegister(v)
	return v.MustCurryWith(f.id.labels())
}

func labelNames(extra []string) []string {
	return append([]string{"profile", "scale_set", "driver"}, extra...)
}

// SetDNSFirewallOK records the DNS forwarder firewall check (rfc GHA-018).
func (r *Recorder) SetDNSFirewallOK(ok bool) {
	v := 0.0
	if ok {
		v = 1
	}
	r.dnsFirewallOK.WithLabelValues().Set(v)
}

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

// JobCompleted implements scaler.Recorder. A zero d (adopted runner: start
// unknown) is not observed.
func (r *Recorder) JobCompleted(result string, d time.Duration) {
	if result == "" {
		result = "unknown"
	}
	r.jobsDone.WithLabelValues(result).Inc()
	if d > 0 {
		r.jobDur.Observe(d.Seconds())
	}
}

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
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// SetReady turns /readyz to 200 (after preflight and adoption).
func (r *Recorder) SetReady() { r.ready.Store(true) }

// Handler serves /metrics, /healthz (process alive) and /readyz.
func (r *Recorder) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(r.reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !r.ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready\n"))
	})
	return mux
}

// Serve listens on addr and serves Handler until ctx ends; it returns the
// bound address (addr may use port 0).
func (r *Recorder) Serve(ctx context.Context, addr string, log *slog.Logger) (string, error) {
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
