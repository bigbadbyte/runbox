package metrics

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func scrapeSeg(t *testing.T, r *Registry, q string) (int, string) {
	t.Helper()
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/metrics" + q)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Segments select gatherers; an unknown one is a 400; a name added again
// replaces its gatherer.
func TestSegments(t *testing.T) {
	r := NewRegistry("1.2.3")
	extra := prometheus.NewRegistry()
	g := prometheus.NewGauge(prometheus.GaugeOpts{Name: "extra_value"})
	extra.MustRegister(g)
	g.Set(7)
	r.AddSegment("extra", extra)
	_, all := scrapeSeg(t, r, "")
	for _, want := range []string{"gha_scaleset_build_info", "go_goroutines", "extra_value 7"} {
		if !strings.Contains(all, want) {
			t.Errorf("default scrape lacks %q", want)
		}
	}
	_, only := scrapeSeg(t, r, "?segments=extra")
	if strings.Contains(only, "go_goroutines") || strings.Contains(only, "gha_scaleset_build_info") || !strings.Contains(only, "extra_value 7") {
		t.Errorf("segments=extra leaked other segments or lacks it:\n%s", only)
	}
	_, coreGo := scrapeSeg(t, r, "?segments=core,%20go")
	if strings.Contains(coreGo, "extra_value") || !strings.Contains(coreGo, "go_goroutines") || !strings.Contains(coreGo, "build_info") {
		t.Error("segments=core,go wrong")
	}
	if code, _ := scrapeSeg(t, r, "?segments=nope"); code != 400 {
		t.Errorf("unknown segment: %d", code)
	}
	r.AddSegment("extra", prometheus.NewRegistry())
	if _, out := scrapeSeg(t, r, "?segments=extra"); strings.Contains(out, "extra_value") {
		t.Error("replaced segment still served")
	}
	if got := strings.Join(r.Segments(), ","); got != "core,go,extra" {
		t.Errorf("segments: %s", got)
	}
}
