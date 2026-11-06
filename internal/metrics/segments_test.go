package metrics

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

type fakeStats struct {
	m   map[string]int64
	err error
}

func (f fakeStats) Stats(context.Context) (map[string]int64, error) { return f.m, f.err }

func scrapeSeg(t *testing.T, r *Recorder, q string) (int, string) {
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

func TestSegments(t *testing.T) {
	r := New("1.2.3")
	gw := prometheus.NewRegistry()
	gw.MustRegister(NewGatewayCollector(fakeStats{m: map[string]int64{"blobHits": 7, "usedBytes": 1024, "staleServed": 2}}))
	r.AddSegment("gateway", gw)

	_, all := scrapeSeg(t, r, "")
	for _, want := range []string{"gha_scaleset_build_info", "go_goroutines", "gha_scaleset_gateway_up 1", "gha_scaleset_gateway_blob_hits_total 7", "gha_scaleset_gateway_stale_served_total 2"} {
		if !strings.Contains(all, want) {
			t.Errorf("default scrape lacks %q", want)
		}
	}
	_, onlyGW := scrapeSeg(t, r, "?segments=gateway")
	if strings.Contains(onlyGW, "go_goroutines") || strings.Contains(onlyGW, "gha_scaleset_build_info") || !strings.Contains(onlyGW, "gateway_cache_used_bytes 1024") {
		t.Errorf("segments=gateway leaked other segments or lacks gateway:\n%s", onlyGW)
	}
	_, coreGo := scrapeSeg(t, r, "?segments=core,go")
	if strings.Contains(coreGo, "gateway_") || !strings.Contains(coreGo, "go_goroutines") {
		t.Error("segments=core,go wrong")
	}
	if code, _ := scrapeSeg(t, r, "?segments=nope"); code != 400 {
		t.Errorf("unknown segment: %d", code)
	}
	if got := strings.Join(r.Segments(), ","); got != "core,go,gateway" {
		t.Errorf("segments: %s", got)
	}
}

func TestGatewayDown(t *testing.T) {
	r := New("1")
	gw := prometheus.NewRegistry()
	gw.MustRegister(NewGatewayCollector(fakeStats{err: errors.New("no socket")}))
	r.AddSegment("gateway", gw)
	_, out := scrapeSeg(t, r, "?segments=gateway")
	if !strings.Contains(out, "gha_scaleset_gateway_up 0") || strings.Contains(out, "blob_hits") {
		t.Errorf("gateway down: %s", out)
	}
}
