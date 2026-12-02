package metrics

import (
	"strings"
	"testing"
)

func TestDaemonSeries(t *testing.T) {
	g := NewRegistry("1")
	g.ConfigReload("applied")
	g.ConfigReload("applied")
	g.ConfigReload("invalid")
	g.SetGlobalMax(7)
	g.SetGlobalUsed(3)
	_, body := scrape(t, g.Handler(), "/metrics")
	for _, want := range []string{
		`gha_scaleset_config_reloads_total{result="applied"} 2`,
		`gha_scaleset_config_reloads_total{result="invalid"} 1`,
		"gha_scaleset_global_max_runners 7",
		"gha_scaleset_global_runners 3",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}
