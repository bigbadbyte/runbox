package scaler

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// RunnerVolume is a per-runner volume (gha-scaleset scaler.RunnerVolume,
// rfc GHA-032): prepared before the runner's sandbox exists (the hub
// profile binds it by the runner's name) and released once it is gone.
type RunnerVolume interface {
	Name() string
	Prepare(runner string) error
	Release(runner string) error
}

// Refresher, if a RunnerVolume implements it, is offered every finished
// runner that ran a job, after its sandbox is gone and before Release (its
// data is quiescent): a cloned volume may promote it to the next base.
type Refresher interface {
	Finished(ctx context.Context, runner string, job JobInfo)
}

// Lister, if a RunnerVolume implements it, names the runners it holds
// something for (after a crash some may be gone).
type Lister interface {
	Runners() ([]string, error)
}

// Gate, if a RunnerVolume implements it, can hold new runners back (a
// cloned volume below its free-space reserve); the jobs stay queued.
type Gate interface {
	Open() (bool, string)
}

// ResultWait bounds how long a finished runner's refreshable volumes wait
// for its job's result (a variable so tests can shorten it).
var ResultWait = 2 * time.Minute

// volumesOpen: every gated volume accepts a new runner; else why not.
func (s *Scaler) volumesOpen() (bool, string) {
	for _, v := range s.o.Volumes {
		if g, ok := v.(Gate); ok {
			if open, reason := g.Open(); !open {
				return false, reason
			}
		}
	}
	return true, ""
}

// heldLocked: a volume holds new runners back (GitHub keeps the jobs
// queued); logged when the reason changes.
func (s *Scaler) heldLocked() bool {
	open, why := s.volumesOpen()
	if why != s.gated {
		if open {
			s.log.Info("runner volumes accept new runners again")
		} else {
			s.log.Warn("a runner volume holds new runners back; jobs stay queued", "reason", why)
		}
		s.gated = why
	}
	return !open
}

// QueueReason is why new runners are held back ("" = they aren't; "space":
// a cloned volume's storage is below its free-space reserve).
func (s *Scaler) QueueReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gated
}

// prepareVolumes prepares every volume of a new runner; on failure the
// ones prepared are released again.
func (s *Scaler) prepareVolumes(name string) error {
	for i, v := range s.o.Volumes {
		if err := v.Prepare(name); err != nil {
			s.releaseVolumes(name, s.o.Volumes[:i])
			return fmt.Errorf("prepare volume %s: %w", v.Name(), err)
		}
	}
	return nil
}

func (s *Scaler) releaseVolumes(name string, vs []RunnerVolume) {
	for _, v := range vs {
		if err := v.Release(name); err != nil {
			s.log.Warn("release runner volume", "runner", name, "volume", v.Name(), "err", err)
		}
	}
}

// refreshers are the volumes that may refresh from a finished runner.
func (s *Scaler) refreshers() []RunnerVolume {
	var out []RunnerVolume
	for _, v := range s.o.Volumes {
		if _, ok := v.(Refresher); ok {
			out = append(out, v)
		}
	}
	return out
}

// releaseGoneVolumesLocked: r's sandbox is gone. Volumes that can't
// refresh (or a runner that never ran a job) are released now; the
// refreshable ones are offered the job in the background, once its result
// is known (gha-scaleset releaseGone/awaitResult), then released.
func (s *Scaler) releaseGoneVolumesLocked(r *runner) {
	rfs := s.refreshers()
	if len(rfs) == 0 || !r.busy || r.job.Repo == "" {
		s.releaseVolumes(r.name, s.o.Volumes)
		return
	}
	var rest []RunnerVolume
	for _, v := range s.o.Volumes {
		if _, ok := v.(Refresher); !ok {
			rest = append(rest, v)
		}
	}
	s.releaseVolumes(r.name, rest)
	var ch chan string
	if r.job.Result == "" {
		ch = make(chan string, 1)
		s.results[r.name] = ch
	}
	s.bgWG.Add(1)
	go s.refresh(r.name, r.job, rfs, ch)
}

// refresh waits for the job's result (ch nil: known), offers the runner to
// the refreshable volumes, then releases them.
func (s *Scaler) refresh(name string, job JobInfo, rfs []RunnerVolume, ch chan string) {
	defer s.bgWG.Done()
	offer := true
	if ch != nil {
		select {
		case job.Result = <-ch:
		case <-time.After(ResultWait):
			s.log.Info("no job result reported in time: the runner's volumes are not offered for refresh", "runner", name)
			offer = false
		case <-s.quit:
			offer = false
		}
		s.mu.Lock()
		delete(s.results, name)
		s.mu.Unlock()
	}
	if offer {
		for _, v := range rfs {
			v.(Refresher).Finished(context.Background(), name, job)
		}
	}
	s.releaseVolumes(name, rfs)
}

// resultLocked hands a late job result to a gone runner's waiting volumes.
func (s *Scaler) resultLocked(name, result string) {
	if ch, ok := s.results[name]; ok {
		select {
		case ch <- result:
		default:
		}
	}
}

// cleanupStaleVolumes releases the volumes of runners this scaler does not
// know (left by a crash), with this scaler's prefix only (pools may be
// shared). Not under s.mu: Runners may be a helper round trip.
func (s *Scaler) cleanupStaleVolumes() {
	for _, v := range s.o.Volumes {
		l, ok := v.(Lister)
		if !ok {
			continue
		}
		names, err := l.Runners()
		if err != nil {
			s.log.Warn("list volume runners", "volume", v.Name(), "err", err)
			continue
		}
		for _, n := range names {
			if !strings.HasPrefix(n, s.o.NamePrefix) || s.known(n) {
				continue
			}
			if err := v.Release(n); err != nil {
				s.log.Warn("release stale runner volume", "volume", v.Name(), "runner", n, "err", err)
				continue
			}
			s.log.Info("released stale runner volume", "volume", v.Name(), "runner", n)
		}
	}
}

func (s *Scaler) known(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.runners[name]
	return ok
}
