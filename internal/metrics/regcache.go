package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// RegistryCacheStats fetches the registry cache's counters (its control socket
// /stats). Implemented by regcache.Client.
type RegistryCacheStats interface {
	Stats(ctx context.Context) (map[string]int64, error)
}

// registryCacheCollector turns the registry cache's /stats into Prometheus series on each
// scrape (rfc GHA-007), so one /metrics covers daemon and registry cache.
type registryCacheCollector struct {
	src     RegistryCacheStats
	up      *prometheus.Desc
	counter map[string]*prometheus.Desc
	gauge   map[string]*prometheus.Desc
}

// NewRegistryCacheCollector returns a collector for the "registry_cache" segment.
func NewRegistryCacheCollector(src RegistryCacheStats) prometheus.Collector {
	d := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc(prometheus.BuildFQName(ns, "registry_cache", name), help, nil, nil)
	}
	return &registryCacheCollector{
		src: src,
		up:  d("up", "1 if the registry cache's control socket answered this scrape."),
		counter: map[string]*prometheus.Desc{
			"manifestHits":   d("manifest_hits_total", "Manifests served from cache (after the upstream access check)."),
			"manifestMisses": d("manifest_misses_total", "Manifests fetched from upstream."),
			"blobHits":       d("blob_hits_total", "Layers/blobs served from cache."),
			"blobMisses":     d("blob_misses_total", "Layers/blobs fetched from upstream."),
			"bytesFromCache": d("bytes_served_total", "Bytes served to runners from cache."),
			"bytesUpstream":  d("upstream_bytes_total", "Bytes fetched from upstream registries."),
			"refused":        d("refused_total", "Requests refused because upstream refused this runner (401/403/404) or failed."),
			"unknownRunner":  d("unknown_runner_total", "Requests with an unknown runner token."),
			"upstreamHEAD":   d("upstream_head_total", "Upstream manifest checks (HEAD)."),
			"upstreamGET":    d("upstream_get_total", "Upstream fetches (GET)."),
			"notStored":      d("not_stored_total", "Objects passed through without caching (cap reached or digest mismatch)."),
			"staleServed":    d("stale_served_total", "Cached manifests served while the upstream registry was unreachable."),
			"evicted":        d("evicted_total", "Objects removed by the sweeper."),
			"evictedBytes":   d("evicted_bytes_total", "Bytes removed by the sweeper."),
		},
		gauge: map[string]*prometheus.Desc{
			"runners":       d("runners", "Runner tokens registered with the registry cache."),
			"objects":       d("objects", "Objects in the cache."),
			"usedBytes":     d("used_bytes", "Bytes stored in the cache."),
			"reservedBytes": d("reserved_bytes", "Bytes held by in-flight downloads."),
			"limitBytes":    d("limit_bytes", "Cache size limit."),
		},
	}
}

func (c *registryCacheCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.up
	for _, d := range c.counter {
		ch <- d
	}
	for _, d := range c.gauge {
		ch <- d
	}
}

func (c *registryCacheCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m, err := c.src.Stats(ctx)
	if err != nil {
		ch <- prometheus.MustNewConstMetric(c.up, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(c.up, prometheus.GaugeValue, 1)
	for k, d := range c.counter {
		if v, ok := m[k]; ok {
			ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v))
		}
	}
	for k, d := range c.gauge {
		if v, ok := m[k]; ok {
			ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, float64(v))
		}
	}
}
