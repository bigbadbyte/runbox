package metrics

import (
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/runbox/adapters/ci/scaler"
)

// Options are gha-scaleset's global metrics switches (rfc GHA-013).
type Options struct {
	// Exemplars: attach {workflow_run_id, runner, event} to histogram
	// observations and serve OpenMetrics when the scraper asks for it.
	Exemplars bool
	// NativeHistograms: every histogram also carries a native (sparse)
	// form. Only visible in the protobuf exposition; the classic _bucket
	// series are always there.
	NativeHistograms bool
	// RunLabels: workflow_run_id, job_id, event on every runner series.
	RunLabels bool
	// Namespace prefixes every series ("" = DefaultNamespace; RFC 002: a
	// CI profile's own namespace).
	Namespace string
	// AlsoNamespace: serve every family a second time under this namespace
	// ("" = no; runbox 1.0's metrics.legacyNames, gha_scaleset_*).
	AlsoNamespace string
}

// DefaultNamespace is gha-scaleset's.
const DefaultNamespace = "gha_scaleset"

// ns is o's namespace.
func (o Options) ns() string {
	if o.Namespace == "" {
		return DefaultNamespace
	}
	return o.Namespace
}

// optionsOf is opts[0], else DefaultOptions.
func optionsOf(opts []Options) Options {
	if len(opts) > 0 {
		return opts[0]
	}
	return DefaultOptions
}

// DefaultOptions: exemplars on, the rest off (config defaults).
var DefaultOptions = Options{Exemplars: true}

// Native histogram shape: factor 1.1 = schema 3 (buckets ~9% wide), at most
// 160 buckets per histogram (resolution is lowered beyond that, never reset).
const (
	nativeFactor     = 1.1
	nativeMaxBuckets = 160
)

// histOpts adds the native form to h if enabled.
func (o Options) histOpts(h prometheus.HistogramOpts) prometheus.HistogramOpts {
	if o.NativeHistograms {
		h.NativeHistogramBucketFactor = nativeFactor
		h.NativeHistogramMaxBucketNumber = nativeMaxBuckets
		h.NativeHistogramZeroThreshold = prometheus.DefNativeHistogramZeroThreshold
	}
	return h
}

// exemplar returns the exemplar labels for r, nil if there is no run id or
// exemplars are off. Labels are dropped from the end (event, then runner)
// until they fit the OpenMetrics limit of 128 runes.
func (o Options) exemplar(r scaler.Run) prometheus.Labels {
	if !o.Exemplars || r.WorkflowRunID == "" {
		return nil
	}
	kv := [][2]string{{"workflow_run_id", r.WorkflowRunID}, {"runner", r.Runner}, {"event", r.Event}}
	for n := len(kv); n > 0; n-- {
		l, runes := prometheus.Labels{}, 0
		for _, p := range kv[:n] {
			if p[1] == "" {
				continue
			}
			l[p[0]] = p[1]
			runes += utf8.RuneCountInString(p[0]) + utf8.RuneCountInString(p[1])
		}
		if runes <= prometheus.ExemplarMaxRunes {
			return l
		}
	}
	return nil
}

// observe records v, with an exemplar for r when enabled.
func (o Options) observe(h prometheus.Observer, v float64, r scaler.Run) {
	if ex := o.exemplar(r); ex != nil {
		if eo, ok := h.(prometheus.ExemplarObserver); ok {
			eo.ObserveWithExemplar(v, ex)
			return
		}
	}
	h.Observe(v)
}

// histVec registers a histogram with the scale set's label names.
func (f factory) histVec(name, help string, buckets []float64, extra ...string) *prometheus.HistogramVec {
	v := prometheus.NewHistogramVec(f.opts.histOpts(prometheus.HistogramOpts{Namespace: f.opts.ns(), Name: name, Help: help, Buckets: buckets}),
		labelNames(extra))
	f.reg.MustRegister(v)
	return v
}
