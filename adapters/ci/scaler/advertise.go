package scaler

// Capacity advertising (gha-scaleset rfc GHA-041): the scale set tells GitHub
// how many runners it can really take, so a host whose room is booked stops
// being given jobs it would only queue, and GitHub sends them to another
// scale set with the same labels.

// advertised is what the pool offers GitHub: what it already holds
// (committed: runners, or the jobs it was given, whichever is more) plus
// what fits, within maxRunners. Never below committed: lower would only read
// as over capacity. fits < 0 (no admission limit) advertises maxRunners.
func advertised(committed, fits, maxRunners int) int {
	if fits < 0 {
		return max(maxRunners, committed)
	}
	return max(committed, min(maxRunners, committed+fits))
}

// Capacity implements ci.CapacityAdvertiser: how many jobs this pool should
// be given. The CI driver asks after every event, before its next poll.
// Off (no Fits): MaxRunners, as before.
func (s *Scaler) Capacity() int {
	l := s.live()
	if l.Fits == nil {
		return l.MaxRunners
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	committed := max(len(s.runners), l.MinRunners+s.desired)
	s.advertised = advertised(committed, l.Fits(), l.MaxRunners)
	return s.advertised
}
