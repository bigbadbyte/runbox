package metrics

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// RFC 002: a profile's own namespace replaces gha_scaleset on every series.
func TestNamespace(t *testing.T) {
	o := Options{Exemplars: true, NativeHistograms: true, RunLabels: true, Namespace: "ci_test"}
	rec := &recordingRegistry{Registry: prometheus.NewRegistry()}
	r := newRegistry("1.2.3", o, rec)
	r.Profile(ID{Profile: "p", ScaleSet: "s", Driver: "fake"})
	c := NewRunnerCollector(cgFixture(t, "cid1"), func(context.Context, string) (int, error) { return 0, nil },
		func(string) []DiskDir { return nil }, o)
	p := NewPerRun(time.Hour, 10, "", nil)
	c.EnablePerRun(p)
	lines := append(rec.descs, describe(c)...)
	lines = append(lines, describe(p)...)
	lines = append(lines, describe(NewCloneCollector(o))...)
	lines = append(lines, describe(NewDNSCollector(&fakeDNSStats{}, o))...)
	lines = append(lines, describe(NewRegistryCacheCollector(fakeStats{}, o))...)
	if len(lines) < 100 {
		t.Fatalf("only %d series", len(lines))
	}
	for _, l := range lines {
		if !strings.Contains(l, `fqName: "ci_test_`) {
			t.Errorf("not in namespace: %s", l)
		}
	}
}
