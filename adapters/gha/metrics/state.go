package metrics

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

// stateVecs are the per-scale-set series set from the scaler's state or
// once per profile, uncurried.
type stateVecs struct {
	queue, images, runtime *prometheus.GaugeVec
	restarts               *prometheus.CounterVec
}

func newStateVecs(f factory) stateVecs {
	return stateVecs{
		queue: f.gaugeVec("queue_length", "Jobs assigned to this profile that have no runner yet (target minus current runners), "+
			"by why they wait: slots (maxRunners reached), cpus/memory/disk/memAvailable (the runner's min didn't fit, rfc GHA-011), "+
			"reserved (room kept for a higher-priority profile). 0 for reasons that don't apply. rfc GHA-035.", "reason"),
		images: f.gaugeVec("runner_image_info", "Live runners per runner image (reference) and its version "+
			"(the image's version label; empty for images built before 0.21.1).", "image", "version"),
		runtime: f.gaugeVec("runtime_info", "1 per profile: its runner runtime and how its jobs are confined from the host "+
			"(userns: user namespace, root inside is not root outside; container: namespaces, no host devices, read-only /sys, "+
			"a job can deliberately escape; sandbox: host runner in a copy-on-write sandbox; vm: own kernel). rfc GHA-017.",
			"runtime", "confinement"),
		restarts: f.counterVec("profile_restarts_total", "Profile listener restarts after errors."),
	}
}

// state are stateVecs curried with one scale set's labels.
type state struct {
	l                      prometheus.Labels    // the scale set's labels
	all                    stateVecs            // uncurried, for dropping the scale set's series
	queue, images, runtime *prometheus.GaugeVec // curried
	restarts               prometheus.Counter
}

func (v stateVecs) curry(l prometheus.Labels) state {
	return state{l: l, all: v, queue: v.queue.MustCurryWith(l), images: v.images.MustCurryWith(l), runtime: v.runtime.MustCurryWith(l),
		restarts: v.restarts.With(l)}
}

// observeState sets queue_length (the current reason only; the others 0)
// and runner_image_info (images no runner uses drop out).
func (r *Recorder) observeState(st scaler.Stats) {
	for _, reason := range scaler.QueueReasons {
		v := 0.0
		if st.Queue > 0 && reason == st.QueueReason {
			v = float64(st.Queue)
		}
		r.state.queue.WithLabelValues(reason).Set(v)
	}
	n := map[scaler.RunnerImage]int{}
	for _, i := range st.Images {
		n[i]++
	}
	r.state.all.images.DeletePartialMatch(r.state.l)
	for i, c := range n {
		r.state.images.WithLabelValues(i.Ref, i.Version).Set(float64(c))
	}
}

// Runtime sets runtime_info: the profile's runner runtime and its
// confinement (rfc GHA-017). The previous value is dropped.
func (r *Recorder) Runtime(runtime, confinement string) {
	r.state.all.runtime.DeletePartialMatch(r.state.l)
	r.state.runtime.WithLabelValues(runtime, confinement).Set(1)
}

// Restarted counts a CI session restart after an error.
func (r *Recorder) Restarted() { r.state.restarts.Inc() }
