package metrics

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

type fakeStats struct {
	m   map[string]int64
	err error
}

func (f fakeStats) Stats(context.Context) (map[string]int64, error) { return f.m, f.err }

func TestRegistryCacheCollector(t *testing.T) {
	r := NewRegistry("1.2.3")
	gw := prometheus.NewRegistry()
	gw.MustRegister(NewRegistryCacheCollector(fakeStats{m: map[string]int64{"blobHits": 7, "usedBytes": 1024, "staleServed": 2,
		"evicted:ttl": 3, "evictedBytes:full": 4096, "ruleBytes:default": 99, "other": 1}}))
	r.AddSegment("registry_cache", gw)
	_, all := scrapeSeg(t, r, "")
	for _, want := range []string{"gha_scaleset_build_info", "go_goroutines", "gha_scaleset_registry_cache_up 1",
		"gha_scaleset_registry_cache_blob_hits_total 7", "gha_scaleset_registry_cache_stale_served_total 2",
		"gha_scaleset_registry_cache_used_bytes 1024", `gha_scaleset_registry_cache_evicted_by_reason_total{reason="ttl"} 3`,
		`gha_scaleset_registry_cache_evicted_bytes_by_reason_total{reason="full"} 4096`,
		`gha_scaleset_registry_cache_rule_bytes{rule="default"} 99`} {
		if !strings.Contains(all, want) {
			t.Errorf("default scrape lacks %q", want)
		}
	}
	_, only := scrapeSeg(t, r, "?segments=registry_cache")
	if strings.Contains(only, "go_goroutines") || strings.Contains(only, "gha_scaleset_build_info") {
		t.Errorf("segments=registry_cache leaked other segments:\n%s", only)
	}
	down := prometheus.NewRegistry()
	down.MustRegister(NewRegistryCacheCollector(fakeStats{err: errors.New("down")}))
	r.AddSegment("registry_cache", down)
	if _, out := scrapeSeg(t, r, "?segments=registry_cache"); !strings.Contains(out, "gha_scaleset_registry_cache_up 0") ||
		strings.Contains(out, "blob_hits") {
		t.Errorf("cache down: only up 0\n%s", out)
	}
}
