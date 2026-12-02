package metrics

import (
	"fmt"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// segments maps name -> gatherer, selected with /metrics?segments=a,b
// (default all). "core" = scale set and daemon series, "go" = Go runtime
// and process; more are added by the daemon (runners, per_run, clonevol,
// registry_cache, dns), as in gha-scaleset.
type segments struct {
	segMu    sync.RWMutex
	segs     map[string]prometheus.Gatherer
	segOrder []string
}

func newSegments(core, goReg prometheus.Gatherer) segments {
	return segments{segs: map[string]prometheus.Gatherer{"core": core, "go": goReg}, segOrder: []string{"core", "go"}}
}

// AddSegment registers an extra segment (safe while serving). A name added
// again replaces the earlier gatherer (a restarted profile's collector).
func (s *segments) AddSegment(name string, g prometheus.Gatherer) {
	s.segMu.Lock()
	defer s.segMu.Unlock()
	if _, ok := s.segs[name]; !ok {
		s.segOrder = append(s.segOrder, name)
	}
	s.segs[name] = g
}

// Segments returns the registered segment names in order.
func (s *segments) Segments() []string {
	s.segMu.RLock()
	defer s.segMu.RUnlock()
	return append([]string{}, s.segOrder...)
}

// gatherer returns the gatherers for a ?segments= value ("" = all).
func (s *segments) gatherer(q string) (prometheus.Gatherers, error) {
	s.segMu.RLock()
	defer s.segMu.RUnlock()
	names := s.segOrder
	if q != "" {
		names = strings.Split(q, ",")
	}
	out := make(prometheus.Gatherers, 0, len(names))
	for _, n := range names {
		g, ok := s.segs[strings.TrimSpace(n)]
		if !ok {
			return nil, fmt.Errorf("unknown segment %q (have %s)", strings.TrimSpace(n), strings.Join(s.segOrder, ","))
		}
		out = append(out, g)
	}
	return out, nil
}
