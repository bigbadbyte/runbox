package metrics

// Cloned volume metrics (rfc GHA-032). Per-profile events (promotions, clone
// setup time) live in segment "core"; the pool's state (base sizes and age,
// clone sizes, free space, limits) is per volume and host-wide, gathered on
// scrape by CloneCollector (segment "clonevol").

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// cloneEvents are the per-profile cloned-volume counters.
type cloneEvents struct {
	refresh *prometheus.CounterVec   // result, reason
	setup   *prometheus.HistogramVec // clone creation seconds
}

func newCloneEvents(o Options) cloneEvents {
	return cloneEvents{
		refresh: counterVec("volume_refresh_total", "Finished runners offered to refresh a cloned volume's base (rfc GHA-032), by result "+
			"(promoted = staged as latest, skipped, failed) and reason (too_large: above source.clone.maxSize; low_space: below the free-space reserve).",
			pl("result", "reason")),
		setup: histVec(o, "volume_clone_seconds", "Time to create a runner's clone of the base.", []float64{.005, .01, .05, .1, .5, 1, 5}, pl()),
	}
}

func (e cloneEvents) collectors() []prometheus.Collector {
	return []prometheus.Collector{e.refresh, e.setup}
}

// ClonePromotion counts one refresh outcome (clonevol.Options.OnPromotion).
func (p *Profile) ClonePromotion(result, reason string) {
	if p == nil {
		return
	}
	l := p.with("result", result)
	l["reason"] = reason
	p.r.cloneEvents.refresh.With(l).Inc()
}

// CloneSetup observes a clone's creation time (clonevol.Options.OnCloneSetup).
func (p *Profile) CloneSetup(seconds float64) {
	if p != nil {
		p.r.cloneEvents.setup.With(p.l).Observe(seconds)
	}
}

// CloneStats is one cloned volume's state; sizes < 0 are unknown and left
// out, never reported as 0 (PROJECT.md invariant 11).
type CloneStats struct {
	URI, Backend             string
	ActiveBytes, LatestBytes int64
	ActiveAgeSeconds         float64 // 0 = no active base (series left out)
	FreeBytes                int64
	VolumeLimit, BaseLimit   int64 // 0 = unlimited (series left out)
	Clones                   map[string][2]int64
}

// CloneCollector reports every registered pool's stats on scrape.
type CloneCollector struct {
	mu    sync.Mutex
	pools map[string]func() CloneStats

	base, age, free, limit, clone *prometheus.Desc
}

// NewCloneCollector returns an empty collector (register pools with Add).
func NewCloneCollector() *CloneCollector {
	n := func(s string) string { return "gha_scaleset_volume_" + s }
	return &CloneCollector{pools: map[string]func() CloneStats{},
		base:  prometheus.NewDesc(n("base_bytes"), "Size of a cloned volume's base, by slot (active: what runners clone; latest: staged, swapped in after refresh.interval).", []string{"volume", "uri", "backend", "slot"}, nil),
		age:   prometheus.NewDesc(n("base_age_seconds"), "Age of the active base (since it became active).", []string{"volume", "uri"}, nil),
		free:  prometheus.NewDesc(n("fs_free_bytes"), "Free space on the cloned volume's filesystem.", []string{"volume", "uri"}, nil),
		limit: prometheus.NewDesc(n("size_limit_bytes"), "Configured limits (kind=runner: volumes.docker.maxSize, base + growth; kind=base: source.clone.maxSize). Absent = unlimited.", []string{"volume", "uri", "kind"}, nil),
		clone: prometheus.NewDesc(n("clone_bytes"), "Per live clone: kind=own (its growth past the base), kind=total (all it references).", []string{"volume", "uri", "runner", "kind"}, nil),
	}
}

// Add registers a pool's stats function (one per URI).
func (c *CloneCollector) Add(uri string, f func() CloneStats) {
	c.mu.Lock()
	c.pools[uri] = f
	c.mu.Unlock()
}

// Describe implements prometheus.Collector.
func (c *CloneCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.base, c.age, c.free, c.limit, c.clone} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (c *CloneCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	fs := make([]func() CloneStats, 0, len(c.pools))
	for _, f := range c.pools {
		fs = append(fs, f)
	}
	c.mu.Unlock()
	for _, f := range fs {
		c.emit(ch, f())
	}
}

func (c *CloneCollector) emit(ch chan<- prometheus.Metric, s CloneStats) {
	g := func(d *prometheus.Desc, v float64, lv ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, lv...)
	}
	const vol = "docker"
	for slot, v := range map[string]int64{"active": s.ActiveBytes, "latest": s.LatestBytes} {
		if v >= 0 {
			g(c.base, float64(v), vol, s.URI, s.Backend, slot)
		}
	}
	if s.ActiveAgeSeconds > 0 {
		g(c.age, s.ActiveAgeSeconds, vol, s.URI)
	}
	if s.FreeBytes >= 0 {
		g(c.free, float64(s.FreeBytes), vol, s.URI)
	}
	for kind, v := range map[string]int64{"runner": s.VolumeLimit, "base": s.BaseLimit} {
		if v > 0 {
			g(c.limit, float64(v), vol, s.URI, kind)
		}
	}
	for r, v := range s.Clones {
		g(c.clone, float64(v[0]), vol, s.URI, r, "own")
		g(c.clone, float64(v[1]), vol, s.URI, r, "total")
	}
}
