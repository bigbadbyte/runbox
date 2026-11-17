// Scaler side of admission (rfc GHA-011): claim key, deferral log/metrics, wait tracking.
package scaler

import (
	"strings"
	"time"
)

// ledgerKey: the profile's claim key in the shared ledger (one per scaler).
func (s *Scaler) ledgerKey() string { return s.owner() }

// deferAdmission logs a refused start (once per change of reason) and
// tracks the wait for maxWait and the metrics.
func (s *Scaler) deferAdmission(r *Refusal, have, want int) {
	now := s.o.Now()
	reason := strings.Join(r.Short, ",")
	if r.Blocked != "" {
		reason = "reserved:" + r.Blocked
	}
	first := s.waitSince.IsZero()
	if first {
		s.waitSince = now
	}
	if first || reason != s.lastShort {
		s.log.Info("no room for the runner's min, deferring", "reason", r.Error(), "have", have, "want", want)
		s.lastShort = reason
	}
	for _, res := range r.Short {
		if r.Blocked != "" {
			res = "reserved"
		}
		s.o.Metrics.AdmissionDeferred(res)
	}
	if mw := s.live().MaxWait; mw > 0 && !s.overdue && now.Sub(s.waitSince) >= mw {
		s.overdue = true
		s.log.Warn("waiting for room longer than runner.resources.maxWait", "waiting", now.Sub(s.waitSince).Round(time.Second),
			"maxWait", s.live().MaxWait, "need", r.Need.String(), "free", r.Free.String())
		s.o.Metrics.AdmissionOverdue()
	}
}

// noteAdmitted ends a wait (a runner got its room, or nothing is wanted).
func (s *Scaler) noteAdmitted() {
	if s.waitSince.IsZero() {
		return
	}
	s.o.Metrics.AdmissionWait(s.o.Now().Sub(s.waitSince))
	s.waitSince, s.overdue, s.lastShort = time.Time{}, false, ""
}
