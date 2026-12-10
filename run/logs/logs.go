// Package logs is the LogSink port of a run (RFC 004 design 4): where step
// events and the final report go. Local defaults: Console (a terminal) and
// Dir (one JSON-lines file per job instance plus report.json). Add a sink:
// implement Sink; combine sinks with Multi.
package logs

import (
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
)

// Sink receives a run's events (from concurrent jobs) and, once, its report.
type Sink interface {
	Event(instance string, e agent.Event)
	Report(r *exec.Report)
}

// Multi sends everything to each sink in order.
type Multi []Sink

func (m Multi) Event(instance string, e agent.Event) {
	for _, s := range m {
		s.Event(instance, e)
	}
}

func (m Multi) Report(r *exec.Report) {
	for _, s := range m {
		s.Report(r)
	}
}
