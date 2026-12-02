package scaler

import (
	"errors"
	"time"

	"github.com/bigbadbyte/runbox/hub"
)

// OverdueRecorder is an optional Recorder part: waits for room longer than
// Options.AdmissionTimeout (gha-scaleset admission_overdue_total).
type OverdueRecorder interface {
	AdmissionOverdue()
}

// admWait tracks one wait for room (gha-scaleset deferAdmission /
// noteAdmitted): from the first refused start until a start succeeds or
// nothing more is wanted.
type admWait struct {
	since   time.Time
	overdue bool // the timeout was reported for this wait
}

// deferAdmission notes a start the hub refused for lack of room; past
// AdmissionTimeout it warns and counts once per wait. Nothing is evicted:
// the runner keeps waiting.
func (s *Scaler) deferAdmission(err error) {
	var r *hub.Refusal
	if !errors.As(err, &r) && !errors.Is(err, hub.ErrAdmission) {
		return
	}
	now := s.o.Now()
	if s.wait.since.IsZero() {
		s.wait.since = now
	}
	to := s.live().AdmissionTimeout
	if to <= 0 || s.wait.overdue || now.Sub(s.wait.since) < to {
		return
	}
	s.wait.overdue = true
	reason := ""
	if r != nil {
		reason = r.Reason
	}
	s.log.Warn("waiting for room longer than runner.timeouts.admission", "waiting", now.Sub(s.wait.since).Round(time.Second),
		"admission", to, "reason", reason)
	if o, ok := s.o.Recorder.(OverdueRecorder); ok {
		o.AdmissionOverdue()
	}
}

// noteAdmitted ends a wait (a runner got its room, or nothing is wanted).
func (s *Scaler) noteAdmitted() { s.wait = admWait{} }
