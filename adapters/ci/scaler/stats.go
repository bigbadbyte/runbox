package scaler

// Stats is the scaler's state for gauges.
type Stats struct {
	Desired, Idle, Busy, Pending, Min, Max int
	Advertised                             int // capacity told to the CI system; 0 = not advertising
	Online                                 bool
	// Queue: jobs that wait for a runner, and why (QueueReasons; "" when
	// none wait); gha-scaleset queue_length, rfc GHA-035.
	Queue       int
	QueueReason string
	Images      []RunnerImage // per tracked runner
}

// Stats returns the current state.
func (s *Scaler) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.live()
	st := Stats{Desired: s.targetLocked(), Min: l.MinRunners, Max: l.MaxRunners, Advertised: s.advertised, Online: s.online}
	st.Queue, st.QueueReason = s.queueLocked()
	for _, r := range s.runners {
		st.Images = append(st.Images, r.image)
		switch {
		case r.pending:
			st.Pending++
		case r.busy:
			st.Busy++
		default:
			st.Idle++
		}
	}
	return st
}

// Runners returns the tracked runner names, busy ones flagged.
func (s *Scaler) Runners() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]bool, len(s.runners))
	for n, r := range s.runners {
		out[n] = r.busy
	}
	return out
}
