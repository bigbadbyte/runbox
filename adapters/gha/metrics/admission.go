package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

// admVecs are gha-scaleset's admission series (rfc GHA-011), uncurried.
type admVecs struct {
	deferred, capDeferred *prometheus.CounterVec
	wait                  *prometheus.HistogramVec
}

// adm are admVecs curried with one scale set's labels.
type adm struct {
	deferred    *prometheus.CounterVec
	capDeferred prometheus.Counter
	wait        prometheus.Observer
}

var _ scaler.AdmissionRecorder = (*Recorder)(nil)

func newAdmVecs(f factory) admVecs {
	return admVecs{
		deferred: f.counterVec("admission_deferred_total", "Runner starts deferred because the runner's min didn't fit (rfc GHA-011), "+
			"by resource: cpus, memory, disk, memAvailable, or reserved (room kept for a waiting profile).", "resource"),
		capDeferred: f.counterVec("global_cap_deferrals_total", "Runner starts deferred because the server-wide cap was reached."),
		wait: f.histVec("admission_wait_seconds", "Time a profile waited for room for its runner's min "+
			"(first deferral until a runner got it).", durBuckets),
	}
}

func (v admVecs) curry(l prometheus.Labels) adm {
	return adm{deferred: v.deferred.MustCurryWith(l), capDeferred: v.capDeferred.With(l), wait: v.wait.With(l)}
}

// AdmissionDeferred implements scaler.AdmissionRecorder.
func (r *Recorder) AdmissionDeferred(resource string) { r.adm.deferred.WithLabelValues(resource).Inc() }

// CapDeferred implements scaler.AdmissionRecorder.
func (r *Recorder) CapDeferred() { r.adm.capDeferred.Inc() }

// AdmissionWait implements scaler.AdmissionRecorder.
func (r *Recorder) AdmissionWait(d time.Duration) { r.adm.wait.Observe(d.Seconds()) }

// Capacity is an amount of host resources (cpus in cores, memory and disk
// in MiB).
type Capacity struct {
	CPUs     float64
	MemoryMB int64
	DiskMB   int64
}

// host are the daemon-wide capacity gauges (no profile labels).
type host struct{ allocatable, booked *prometheus.GaugeVec }

func newHost(f factory) host {
	ns, reg := f.opts.ns(), f.reg
	h := host{
		allocatable: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "host_allocatable",
			Help: "What runner mins may book: host.capacity - host.reserve (cpus in cores, memory/disk in bytes)."}, []string{"resource"}),
		booked: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "host_booked",
			Help: "Sum of the mins of all runners (all profiles)."}, []string{"resource"}),
	}
	reg.MustRegister(h.allocatable, h.booked)
	return h
}

// SetHostCapacity exports allocatable and booked (MiB in, bytes out).
func (g *Registry) SetHostCapacity(allocatable, booked Capacity) {
	setCapacity(g.h.allocatable, allocatable)
	setCapacity(g.h.booked, booked)
}

func setCapacity(g *prometheus.GaugeVec, c Capacity) {
	g.WithLabelValues("cpus").Set(c.CPUs)
	g.WithLabelValues("memory").Set(float64(c.MemoryMB) * (1 << 20))
	g.WithLabelValues("disk").Set(float64(c.DiskMB) * (1 << 20))
}
