package metrics

import (
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// series renders gathered metrics as sorted "name{k=v,...} value" lines.
func series(t *testing.T, g prometheus.Gatherer) []string {
	t.Helper()
	mfs, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			var ls []string
			for _, l := range m.GetLabel() {
				ls = append(ls, l.GetName()+"="+l.GetValue())
			}
			v := m.GetGauge().GetValue() + m.GetCounter().GetValue() + float64(m.GetHistogram().GetSampleCount())
			out = append(out, mf.GetName()+"{"+strings.Join(ls, ",")+"} "+strconv.FormatFloat(v, 'f', -1, 64))
		}
	}
	sort.Strings(out)
	return out
}

func TestCloneCollector(t *testing.T) {
	c := NewCloneCollector()
	c.Add("/srv/d", func() CloneStats {
		return CloneStats{URI: "/srv/d", Backend: "btrfs", ActiveBytes: 4096, LatestBytes: -1, ActiveAgeSeconds: 60,
			FreeBytes: 100, VolumeLimit: 8192, Clones: map[string][2]int64{"r1": {16, 4112}}}
	})
	reg := prometheus.NewRegistry()
	reg.MustRegister(c)
	got := strings.Join(series(t, reg), "\n")
	want := strings.Join([]string{
		"gha_scaleset_volume_base_age_seconds{uri=/srv/d,volume=docker} 60",
		"gha_scaleset_volume_base_bytes{backend=btrfs,slot=active,uri=/srv/d,volume=docker} 4096",
		"gha_scaleset_volume_clone_bytes{kind=own,runner=r1,uri=/srv/d,volume=docker} 16",
		"gha_scaleset_volume_clone_bytes{kind=total,runner=r1,uri=/srv/d,volume=docker} 4112",
		"gha_scaleset_volume_fs_free_bytes{uri=/srv/d,volume=docker} 100",
		"gha_scaleset_volume_size_limit_bytes{kind=runner,uri=/srv/d,volume=docker} 8192",
	}, "\n")
	if got != want { // latest unknown, base limit unlimited: both left out
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	c.Add("/srv/empty", func() CloneStats {
		return CloneStats{URI: "/srv/empty", ActiveBytes: -1, LatestBytes: -1, FreeBytes: -1}
	})
	if n := len(series(t, reg)); n != 6 {
		t.Fatalf("an empty pool with unknown sizes adds no series: %d", n)
	}
}

func TestCloneEvents(t *testing.T) {
	r := New("t")
	p := r.Profile(ProfileID{Profile: "root", ScaleSet: "ci", Driver: "github"})
	p.ClonePromotion("promoted", "")
	p.ClonePromotion("skipped", "too_large")
	p.CloneSetup(0.002)
	var nilP *Profile
	nilP.ClonePromotion("x", "y")
	nilP.CloneSetup(1)
	var lines []string
	for _, l := range series(t, r.reg) {
		if strings.HasPrefix(l, "gha_scaleset_volume_") {
			lines = append(lines, l)
		}
	}
	got := strings.Join(lines, "\n")
	for _, w := range []string{
		"gha_scaleset_volume_refresh_total{driver=github,profile=root,reason=too_large,result=skipped,scale_set=ci} 1",
		"gha_scaleset_volume_refresh_total{driver=github,profile=root,reason=,result=promoted,scale_set=ci} 1",
		"gha_scaleset_volume_clone_seconds{driver=github,profile=root,scale_set=ci} 1",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %s in:\n%s", w, got)
		}
	}
}
