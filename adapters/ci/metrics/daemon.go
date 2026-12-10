package metrics

import "github.com/prometheus/client_golang/prometheus"

// daemon are the daemon-wide series (no profile labels), as gha-scaleset's.
type daemon struct {
	configReloads         *prometheus.CounterVec
	globalMax, globalUsed prometheus.Gauge
}

func newDaemon(f factory) daemon {
	ns, reg := f.opts.ns(), f.reg
	d := daemon{
		configReloads: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "config_reloads_total",
			Help: "Config reload attempts by result: unchanged, applied, invalid (does not resolve; the current config stays), " +
				"error (fetch failed; the current config stays) (rfc GHA-029)."}, []string{"result"}),
		globalMax:  prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "global_max_runners", Help: "Server-wide runner cap (root maxRunners)."}),
		globalUsed: prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "global_runners", Help: "Runner containers counted against the server-wide cap."}),
	}
	reg.MustRegister(d.configReloads, d.globalMax, d.globalUsed)
	return d
}

// ConfigReload counts one config reload attempt by result (rfc GHA-029).
func (g *Registry) ConfigReload(result string) { g.d.configReloads.WithLabelValues(result).Inc() }

// SetGlobalMax records the server-wide cap (root maxRunners).
func (g *Registry) SetGlobalMax(n int) { g.d.globalMax.Set(float64(n)) }

// SetGlobalUsed records the runners counted against the cap.
func (g *Registry) SetGlobalUsed(n int) { g.d.globalUsed.Set(float64(n)) }
