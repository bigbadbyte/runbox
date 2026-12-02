package scaler

import (
	"errors"
	"fmt"
	"time"
)

// Live is what may change while the scaler runs (gha-scaleset rfc GHA-029:
// config reloaded in-process). Each decision reads one snapshot (live()),
// so it never mixes old and new values; runners already started keep what
// they were started with (the runner template lives in the hub profile).
type Live struct {
	MinRunners, MaxRunners int
	IdleTimeout            time.Duration
	JobTimeout             time.Duration
	StartTimeout           time.Duration
	RemoveTimeout          time.Duration
	AdmissionTimeout       time.Duration
	Fits                   func() int // nil = advertise MaxRunners
}

func liveOf(o Options) Live {
	return Live{MinRunners: o.MinRunners, MaxRunners: o.MaxRunners, IdleTimeout: o.IdleTimeout, JobTimeout: o.JobTimeout,
		StartTimeout: o.StartTimeout, RemoveTimeout: o.RemoveTimeout, AdmissionTimeout: o.AdmissionTimeout, Fits: o.Fits}
}

func (l Live) validate() error {
	if l.MaxRunners < 1 || l.MinRunners < 0 || l.MinRunners > l.MaxRunners {
		return fmt.Errorf("scaler: runners min %d max %d: want 0 <= min <= max, max >= 1", l.MinRunners, l.MaxRunners)
	}
	return nil
}

func (s *Scaler) live() *Live { return s.cur.Load() }

// Update publishes new live values: the next decision uses them. Invalid
// values are refused and the old ones stay.
func (s *Scaler) Update(l Live) error {
	if err := l.validate(); err != nil {
		return err
	}
	if l.StartTimeout > 0 && s.files == nil {
		return errors.New("scaler: the start timeout needs sandboxes that can read files")
	}
	s.cur.Store(&l)
	return nil
}
