package metrics

import (
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

// Helpers shared by the scrape-time collectors (runners, nested, per-run,
// clone volumes), named as in gha-scaleset.

// ProfileID is gha-scaleset's name for ID.
type ProfileID = ID

// Run identifies a job's workflow run in exemplars.
type Run = scaler.Run

// values returns the label values in labelNames order, plus extra.
func (id ID) values(extra ...string) []string {
	return append([]string{id.Profile, id.ScaleSet, id.Driver}, extra...)
}

// pl are the scale set's label names plus extra.
func pl(extra ...string) []string { return labelNames(extra) }

// counterVec and histVec build unregistered series (the caller registers).
func counterVec(o Options, name, help string, labels []string) *prometheus.CounterVec {
	return prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: o.ns(), Name: name, Help: help}, labels)
}

func histVec(o Options, name, help string, buckets []float64, labels []string) *prometheus.HistogramVec {
	return prometheus.NewHistogramVec(o.histOpts(prometheus.HistogramOpts{Namespace: o.ns(), Name: name, Help: help, Buckets: buckets}), labels)
}

// imageLabel shortens a digest reference to 12 hex chars.
func imageLabel(ref string) string {
	if i := strings.Index(ref, "@sha256:"); i > 0 && len(ref) > i+len("@sha256:")+12 {
		return ref[:i+len("@sha256:")+12]
	}
	return ref
}

// builtHistogram is a histogram assembled at scrape time (per-run families):
// a regular prometheus.Histogram fed with the stored observations, exported
// under desc with the given label values. Works for classic and native.
type builtHistogram struct {
	desc   *prometheus.Desc
	labels []*dto.LabelPair
	h      *dto.Histogram
}

func (b builtHistogram) Desc() *prometheus.Desc { return b.desc }
func (b builtHistogram) Write(m *dto.Metric) error {
	m.Label = b.labels
	m.Histogram = b.h
	return nil
}

func buildHistogram(desc *prometheus.Desc, opts prometheus.HistogramOpts, values []float64, labelValues []string) (prometheus.Metric, error) {
	opts.Name = "built" // the histogram is only a calculator; desc names the series
	h := prometheus.NewHistogram(opts)
	for _, v := range values {
		h.Observe(v)
	}
	var m dto.Metric
	if err := h.Write(&m); err != nil {
		return nil, err
	}
	m.Histogram.CreatedTimestamp = nil
	return builtHistogram{desc: desc, labels: prometheus.MakeLabelPairs(desc, labelValues), h: m.Histogram}, nil
}
