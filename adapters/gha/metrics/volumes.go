package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

// prepBuckets are gha-scaleset's (seconds).
var prepBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 8, 13, 20, 30, 45, 60, 90, 120, 180, 300}

// volumes are the per-job volume series (gha-scaleset rfc GHA-035/038).
type volumes struct {
	attach, early *prometheus.CounterVec
	attachTime    prometheus.ObserverVec
}

type volumeVecs struct {
	attach, early *prometheus.CounterVec
	attachTime    *prometheus.HistogramVec
}

var _ scaler.VolumeRecorder = (*Recorder)(nil)

func newVolumeVecs(f factory) volumeVecs {
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: f.opts.ns(), Name: "volume_attach_seconds",
		Help: "Per-job volume attach latency, by kind and phase: scheduled (job reported started until the attach runs; " +
			"shows event-loop queueing), mount (the attach's mount syscalls; rfc GHA-035) and claimed (the job-started " +
			"hook's claim until the repo volume was attached on it; rfc GHA-038).",
		Buckets: prepBuckets}, labelNames([]string{"kind", "phase"}))
	f.reg.MustRegister(h)
	return volumeVecs{
		attach: f.counterVec("volume_attach_total", "Per-job volume attachments, by kind and result.", "kind", "result"),
		early: f.counterVec("volume_early_attach_total", "Per-job volumes attached on the job's own claim before the CI "+
			"system's start message (rfc GHA-038), by result: attached, confirmed (the start message agreed), mismatch "+
			"(it did not: runner killed), expired (no start message in time: runner killed), no_offer (the claim matched "+
			"no job of this pool: waited for the start message).", "result"),
		attachTime: h,
	}
}

func (v volumeVecs) curry(l prometheus.Labels) volumes {
	return volumes{attach: v.attach.MustCurryWith(l), early: v.early.MustCurryWith(l), attachTime: v.attachTime.MustCurryWith(l)}
}

// VolumeAttach implements scaler.VolumeRecorder.
func (r *Recorder) VolumeAttach(kind string, ok bool) {
	res := "ok"
	if !ok {
		res = "error"
	}
	r.vol.attach.WithLabelValues(kind, res).Inc()
}

// VolumeAttachTime implements scaler.VolumeRecorder.
func (r *Recorder) VolumeAttachTime(kind, phase string, d time.Duration) {
	r.vol.attachTime.WithLabelValues(kind, phase).Observe(d.Seconds())
}

// EarlyAttach implements scaler.VolumeRecorder.
func (r *Recorder) EarlyAttach(result string) { r.vol.early.WithLabelValues(result).Inc() }
