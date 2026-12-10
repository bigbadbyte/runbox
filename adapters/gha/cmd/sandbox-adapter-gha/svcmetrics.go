package main

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/hostsvc"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
)

// serviceMetrics registers the host services' segments as gha-scaleset does:
// "registry_cache" with registryCache.enabled, "dns" with dns.enabled and a
// profile whose runners use the forwarder. Both read the service's /stats
// on each scrape (up 0 while it doesn't answer).
func serviceMetrics(res *config.Resolved, reg *metrics.Registry) {
	if res.RegistryCache.Enabled {
		g := prometheus.NewRegistry()
		g.MustRegister(metrics.NewRegistryCacheCollector(hostsvc.NewCacheClient(res.RegistryCache.Control), reg.Options()))
		reg.AddSegment("registry_cache", g)
	}
	if res.DNS.Enabled && anyForwarder(res) {
		g := prometheus.NewRegistry()
		g.MustRegister(metrics.NewDNSCollector(hostsvc.NewDNSControl(res.DNS.Control), reg.Options()))
		reg.AddSegment("dns", g)
	}
}

func anyForwarder(res *config.Resolved) bool {
	for _, p := range res.Profiles {
		if p.Run.UsesForwarder() {
			return true
		}
	}
	return false
}
