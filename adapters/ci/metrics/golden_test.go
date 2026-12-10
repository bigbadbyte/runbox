package metrics

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// The golden files pin every metric the GitHub binary exposes (name, help,
// labels): the generic CI split (RFC 002) must not change them. Regenerate
// with UPDATE_GOLDEN=1 only for an intended change.

// recordingRegistry records the descs of every collector registered with it.
type recordingRegistry struct {
	*prometheus.Registry
	descs []string
}

func (r *recordingRegistry) Register(c prometheus.Collector) error {
	r.descs = append(r.descs, describe(c)...)
	return r.Registry.Register(c)
}

func (r *recordingRegistry) MustRegister(cs ...prometheus.Collector) {
	for _, c := range cs {
		if err := r.Register(c); err != nil {
			panic(err)
		}
	}
}

func describe(c prometheus.Collector) []string {
	ch := make(chan *prometheus.Desc)
	go func() { c.Describe(ch); close(ch) }()
	var out []string
	for d := range ch {
		out = append(out, d.String())
	}
	return out
}

func checkGolden(t *testing.T, name string, lines []string) {
	t.Helper()
	sort.Strings(lines)
	got := strings.Join(lines, "\n") + "\n"
	path := filepath.Join("testdata", name+".golden")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with UPDATE_GOLDEN=1)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s (UPDATE_GOLDEN=1 to accept):\n%s", name, path, lineDiff(string(want), got))
	}
}

// lineDiff lists lines only in want (-) or only in got (+).
func lineDiff(want, got string) string {
	in := func(s string) map[string]bool {
		m := map[string]bool{}
		for _, l := range strings.Split(s, "\n") {
			m[l] = true
		}
		return m
	}
	w, g := in(want), in(got)
	var b strings.Builder
	for _, l := range strings.Split(want, "\n") {
		if !g[l] {
			b.WriteString("- " + l + "\n")
		}
	}
	for _, l := range strings.Split(got, "\n") {
		if !w[l] {
			b.WriteString("+ " + l + "\n")
		}
	}
	return b.String()
}

var goldenOptions = map[string]Options{
	"default": DefaultOptions,
	"all":     {Exemplars: true, NativeHistograms: true, RunLabels: true},
}

func TestGoldenCoreMetrics(t *testing.T) {
	for name, o := range goldenOptions {
		t.Run(name, func(t *testing.T) {
			rec := &recordingRegistry{Registry: prometheus.NewRegistry()}
			r := newRegistry("1.2.3", o, rec)
			r.Profile(ID{Profile: "gha", ScaleSet: "acme", Driver: "github"})
			checkGolden(t, "core_"+name, rec.descs)
		})
	}
}

func TestGoldenSegmentMetrics(t *testing.T) {
	for name, o := range goldenOptions {
		t.Run(name, func(t *testing.T) {
			c := NewRunnerCollector(cgFixture(t, "cid1"), func(context.Context, string) (int, error) { return 0, nil },
				func(string) []DiskDir { return nil }, o)
			p := NewPerRun(time.Hour, 10, "", nil)
			c.EnablePerRun(p)
			lines := prefixed("runners", describe(c))
			lines = append(lines, prefixed("per_run", describe(p))...)
			lines = append(lines, prefixed("clonevol", describe(NewCloneCollector()))...)
			lines = append(lines, prefixed("dns", describe(NewDNSCollector(&fakeDNSStats{})))...)
			lines = append(lines, prefixed("registry_cache", describe(NewRegistryCacheCollector(fakeStats{})))...)
			checkGolden(t, "segments_"+name, lines)
		})
	}
}

func prefixed(seg string, lines []string) []string {
	for i := range lines {
		lines[i] = seg + " " + lines[i]
	}
	return lines
}
