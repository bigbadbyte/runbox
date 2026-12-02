package scaler

import (
	"errors"
	"slices"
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
// the runner keeps waiting. A refusal by the global runner cap only counts
// (gha-scaleset: the min was booked, so it is no wait for room).
func (s *Scaler) deferAdmission(err error) {
	var r *hub.Refusal
	if !errors.As(err, &r) && !errors.Is(err, hub.ErrAdmission) {
		return
	}
	var causes []string
	if r != nil {
		causes = r.Causes
	}
	s.queueReason = queueReason(causes)
	if slices.Contains(causes, QueueSlots) {
		s.arec().CapDeferred()
		s.noteAdmitted()
		return
	}
	for _, c := range causes {
		s.arec().AdmissionDeferred(c)
	}
	s.waitLonger(r)
}

// waitLonger starts or continues the wait for room; past AdmissionTimeout
// it warns and counts once per wait.
func (s *Scaler) waitLonger(r *hub.Refusal) {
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

// noteAdmitted ends a wait (a runner got its room, or nothing is wanted)
// and records how long it was.
func (s *Scaler) noteAdmitted() {
	if !s.wait.since.IsZero() {
		s.arec().AdmissionWait(s.o.Now().Sub(s.wait.since))
	}
	s.wait = admWait{}
}

// Queue reasons (gha-scaleset queue_length): slots (maxRunners or the
// global cap), the short resources of the runner's min (cpus, memory,
// disk, memAvailable), reserved (room kept for a waiting profile), space
// (a cloned volume's storage, QueueReason).
const QueueSlots = "slots"

// QueueReasons are every reason label of queue_length.
var QueueReasons = []string{QueueSlots, "cpus", "memory", "disk", "memAvailable", "reserved", "space"}

// queueReason: the first cause of a refusal, else slots.
func queueReason(causes []string) string {
	if len(causes) > 0 && slices.Contains(QueueReasons, causes[0]) {
		return causes[0]
	}
	return QueueSlots
}

func (s *Scaler) setQueueLocked(reason string) { s.queueReason = reason }

// queueLocked: how many wanted runners wait and why. Jobs beyond
// maxRunners wait on slots even though reconcile stops at the cap
// (gha-scaleset rfc GHA-035).
func (s *Scaler) queueLocked() (int, string) {
	l, have := s.live(), len(s.runners)
	if capped := l.MinRunners + s.desired - l.MaxRunners; capped > 0 && have >= l.MaxRunners {
		return capped, QueueSlots
	}
	if n := s.targetLocked() - have; n > 0 && s.queueReason != "" {
		return n, s.queueReason
	}
	return 0, ""
}
