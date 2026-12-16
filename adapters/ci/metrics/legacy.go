package metrics

import (
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"google.golang.org/protobuf/proto"
)

// legacyGatherer serves every <ns>_* family of g a second time as
// <also>_* (runbox 1.0's metrics.legacyNames: runbox_* and gha_scaleset_*).
// Families with other names pass through once.
type legacyGatherer struct {
	g        prometheus.Gatherer
	ns, also string
}

func (l legacyGatherer) Gather() ([]*dto.MetricFamily, error) {
	fams, err := l.g.Gather()
	out := make([]*dto.MetricFamily, 0, 2*len(fams))
	for _, f := range fams {
		out = append(out, f)
		rest, ok := strings.CutPrefix(f.GetName(), l.ns+"_")
		if !ok {
			continue
		}
		c := proto.Clone(f).(*dto.MetricFamily)
		c.Name = proto.String(l.also + "_" + rest)
		out = append(out, c)
	}
	return out, err
}

// withLegacy wraps g when o serves a second namespace.
func (o Options) withLegacy(g prometheus.Gatherer) prometheus.Gatherer {
	if o.AlsoNamespace == "" || o.AlsoNamespace == o.ns() {
		return g
	}
	return legacyGatherer{g: g, ns: o.ns(), also: o.AlsoNamespace}
}
