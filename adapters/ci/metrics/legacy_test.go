package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func TestNoAlsoNamespaceServesOnce(t *testing.T) {
	r := NewRegistry("1.0.0", Options{Namespace: "runbox"})
	r.SetGlobalMax(3)
	_, out := scrape(t, r.Handler(), "/metrics")
	if !strings.Contains(out, "runbox_global_max_runners 3") || strings.Contains(out, "gha_scaleset_") {
		t.Fatalf("want runbox_* only:\n%s", out)
	}
}

// runbox 1.0's metrics.legacyNames: every runbox_* family also as gha_scaleset_*.
func TestAlsoNamespaceServesEveryFamilyTwice(t *testing.T) {
	r := NewRegistry("1.0.0", Options{Namespace: "runbox", AlsoNamespace: "gha_scaleset"})
	r.SetGlobalMax(3)
	extra := prometheus.NewRegistry()
	extra.MustRegister(prometheus.NewGauge(prometheus.GaugeOpts{Name: "runbox_dns_listening", Help: "x"}))
	extra.MustRegister(prometheus.NewGauge(prometheus.GaugeOpts{Name: "unrelated_total", Help: "x"}))
	r.AddSegment("dns", extra)
	_, out := scrape(t, r.Handler(), "/metrics")
	for _, want := range []string{"runbox_global_max_runners 3", "gha_scaleset_global_max_runners 3",
		"runbox_dns_listening 0", "gha_scaleset_dns_listening 0", "# HELP gha_scaleset_build_info"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Count(out, "unrelated_total 0") != 1 {
		t.Error("only runbox_* families get a second copy")
	}
	_, out = scrape(t, r.Handler(), "/metrics?segments=core")
	if !strings.Contains(out, "gha_scaleset_build_info") {
		t.Error("second copy missing with ?segments=")
	}
}

func TestAlsoNamespaceSameAsNamespaceIsOff(t *testing.T) {
	g := prometheus.NewRegistry()
	if (Options{AlsoNamespace: DefaultNamespace}).withLegacy(g) != prometheus.Gatherer(g) {
		t.Fatal("the same namespace twice must not be wrapped")
	}
}
