package main

import (
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
)

// The services' segments exist only as in gha-scaleset: registry_cache with
// registryCache.enabled, dns with dns.enabled and a forwarder user. A
// service that doesn't answer shows up 0.
func TestServiceMetrics(t *testing.T) {
	dir := t.TempDir()
	c := &config.Config{}
	res := oneProfile(c)
	res.RegistryCache.Control, res.DNS.Control = dir+"/none-cache.sock", dir+"/none-dns.sock"
	reg := metrics.NewRegistry("1")
	serviceMetrics(res, reg)
	if got := strings.Join(reg.Segments(), ","); got != "core,go" {
		t.Fatalf("nothing enabled: segments %s", got)
	}
	res.RegistryCache.Enabled, res.DNS.Enabled = true, true
	serviceMetrics(res, reg)
	if got := strings.Join(reg.Segments(), ","); got != "core,go,registry_cache" {
		t.Fatalf("dns without a forwarder user: segments %s", got)
	}
	c.Run.DNS.Use = "forwarder"
	serviceMetrics(res, reg)
	if got := strings.Join(reg.Segments(), ","); got != "core,go,registry_cache,dns" {
		t.Fatalf("segments %s", got)
	}
	out := scrape(t, reg, "?segments=registry_cache,dns")
	for _, want := range []string{"gha_scaleset_registry_cache_up 0", "gha_scaleset_dns_up 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s:\n%s", want, out)
		}
	}
}
