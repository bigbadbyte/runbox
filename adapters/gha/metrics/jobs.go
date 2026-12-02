package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

// jobVecs are gha-scaleset's job timing series (rfc GHA-013), uncurried.
type jobVecs struct {
	acquired                              *prometheus.CounterVec
	dur, startup, queue, prepPhase, total *prometheus.HistogramVec
}

// jobs are jobVecs curried with one scale set's labels.
type jobs struct {
	acquired                       prometheus.Counter
	dur, startup, queue, prepTotal prometheus.Observer
	prepPhase                      prometheus.ObserverVec
}

var _ scaler.JobRecorder = (*Recorder)(nil)

func newJobVecs(f factory) jobVecs {
	return jobVecs{
		acquired: f.counterVec("jobs_acquired_total", "Jobs acquired from GitHub."),
		dur:      f.histVec("job_duration_seconds", "Job started until completed.", durBuckets),
		startup:  f.histVec("runner_startup_seconds", "Runner container start until its job started.", durBuckets),
		queue:    f.histVec("job_queue_seconds", "Job queued until a runner was assigned (GitHub timestamps).", durBuckets),
		prepPhase: f.histVec("runner_prep_phase_seconds",
			"Job wait, per phase (sequential, add up to runner_prep_seconds): queue (GitHub), dispatch (GitHub message to the daemon, "+
				"incl. waiting for a free slot), register, prepare, container (gha-scaleset), boot, config, dockerd (runner image), "+
				"runner_session (runner login + GitHub assignment), job_fetch (job download), volumes (per-job volumes). "+
				"Warm runners skip register..dockerd.", prepBuckets, "phase"),
		total: f.histVec("runner_prep_seconds", "Job handed to this scale set by GitHub (or queued, when GitHub reports it) "+
			"until its first step can run: the sum of the prep phases.", prepBuckets),
	}
}

func (v jobVecs) curry(l prometheus.Labels) jobs {
	return jobs{acquired: v.acquired.With(l), dur: v.dur.With(l), startup: v.startup.With(l), queue: v.queue.With(l),
		prepTotal: v.total.With(l), prepPhase: v.prepPhase.MustCurryWith(l)}
}

// JobsAcquired implements scaler.JobRecorder.
func (r *Recorder) JobsAcquired(n int) { r.jobs.acquired.Add(float64(n)) }

// JobTimes implements scaler.JobRecorder: startup is runner start -> job
// started, queued GitHub's queued -> assigned (0 = unknown, not observed).
func (r *Recorder) JobTimes(startup, queued time.Duration, run scaler.Run) {
	if startup > 0 {
		r.opts.observe(r.jobs.startup, startup.Seconds(), run)
	}
	if queued > 0 {
		r.opts.observe(r.jobs.queue, queued.Seconds(), run)
	}
}

// JobCompleted implements scaler.Recorder (no run known).
func (r *Recorder) JobCompleted(result string, d time.Duration) {
	r.JobCompletedRun(result, d, scaler.Run{})
}

// JobCompletedRun implements scaler.JobRecorder. A zero d (adopted
// runner: start unknown) is not observed.
func (r *Recorder) JobCompletedRun(result string, d time.Duration, run scaler.Run) {
	if result == "" {
		result = "unknown"
	}
	r.jobsDone.WithLabelValues(result).Inc()
	if d > 0 {
		r.opts.observe(r.jobs.dur, d.Seconds(), run)
	}
}

// Prep implements scaler.JobRecorder: one runner's prep phases and total.
func (r *Recorder) Prep(phases map[string]time.Duration, total time.Duration, run scaler.Run) {
	for name, d := range phases {
		r.opts.observe(r.jobs.prepPhase.WithLabelValues(name), d.Seconds(), run)
	}
	if total > 0 {
		r.opts.observe(r.jobs.prepTotal, total.Seconds(), run)
	}
}
