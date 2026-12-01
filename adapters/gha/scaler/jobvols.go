package scaler

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/hub"
)

// JobVolumes are the per-job volumes (gha-scaleset volumes.repo and
// volumes.workflow): M does the root work (jobvol.Set or the root helper's
// client), Kinds are the configured kinds. Zero = none.
type JobVolumes struct {
	M     jobvol.Manager
	Kinds []string
}

func (v JobVolumes) on() bool { return v.M != nil && len(v.Kinds) > 0 }

// attachTimeout bounds one runner's attach (pid lookup and every kind).
const attachTimeout = time.Minute

// prepareSlots creates the runner's slots before its sandbox exists (the
// spec binds them).
func (s *Scaler) prepareSlots(name string) error {
	if !s.o.JobVolumes.on() {
		return nil
	}
	return s.o.JobVolumes.M.Prepare(name)
}

// releaseSlots detaches and removes the runner's slots (it is gone).
func (s *Scaler) releaseSlots(name string) {
	if !s.o.JobVolumes.on() {
		return
	}
	if err := s.o.JobVolumes.M.Release(name); err != nil {
		s.log.Warn("release job volume slots failed", "runner", name, "err", err)
	}
}

// VolumeRecorder is an optional Recorder part: per-job volume attaches
// (gha-scaleset volume_attach_total, volume_attach_seconds and
// volume_early_attach_total).
type VolumeRecorder interface {
	VolumeAttach(kind string, ok bool)
	VolumeAttachTime(kind, phase string, d time.Duration)
	EarlyAttach(result string)
}

// Attach latency phases (volume_attach_seconds{phase}).
const (
	PhaseScheduled = "scheduled" // job reported started (or claimed) until the attach runs
	PhaseMount     = "mount"     // the attach's mount work
	PhaseClaimed   = "claimed"   // the job's claim until its volume was attached
)

type nopVolumeRecorder struct{}

func (nopVolumeRecorder) VolumeAttach(string, bool)                      {}
func (nopVolumeRecorder) VolumeAttachTime(string, string, time.Duration) {}
func (nopVolumeRecorder) EarlyAttach(string)                             {}

func (s *Scaler) vrec() VolumeRecorder {
	if v, ok := s.o.Recorder.(VolumeRecorder); ok {
		return v
	}
	return nopVolumeRecorder{}
}

// startAttach attaches kinds of the job's volumes into the runner in the
// background (the root helper round trips must not hold up the event or
// other starts; the image's job-started hook waits for the mounts).
// claimed: when the job claimed the runner (zero = not an early attach).
func (s *Scaler) startAttach(ctx context.Context, r *runner, j ci.Job, kinds []string, claimed time.Time) {
	if !s.o.JobVolumes.on() || len(kinds) == 0 {
		return
	}
	name, h, queued := r.name, r.handle, s.o.Now()
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		for _, k := range kinds {
			s.vrec().VolumeAttachTime(k, PhaseScheduled, s.o.Now().Sub(queued))
		}
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attachTimeout)
		defer cancel()
		s.attachKinds(actx, name, h, j, kinds)
		if !claimed.IsZero() {
			for _, k := range kinds {
				s.vrec().VolumeAttachTime(k, PhaseClaimed, s.o.Now().Sub(claimed))
			}
		}
	}()
}

// attachKinds mounts each kind's directory for the job into the runner.
// On failure the job still starts, but the image's job-started hook fails
// it with a clear message instead of letting it write into an empty slot.
func (s *Scaler) attachKinds(ctx context.Context, name string, h hub.Handle, j ci.Job, kinds []string) {
	pid, perr := s.initPid(ctx, h)
	for _, kind := range kinds {
		key, err := jobvol.Key(kind, j.Owner, j.Repository, j.WorkflowRef)
		if err == nil {
			err = perr
		}
		var dir string
		if err == nil {
			t0 := s.o.Now()
			dir, err = s.o.JobVolumes.M.Attach(name, kind, key, pid)
			s.vrec().VolumeAttachTime(kind, PhaseMount, s.o.Now().Sub(t0))
		}
		s.vrec().VolumeAttach(kind, err == nil)
		if err != nil {
			s.log.Error(kind+" volume NOT attached; the job will fail its volume check", "runner", name,
				"key", strings.Join(key, "/"), "workflowRef", j.WorkflowRef, "err", err)
			continue
		}
		s.log.Info(kind+" volume attached", "runner", name, "key", strings.Join(key, "/"), "dir", dir)
	}
}

func (s *Scaler) initPid(ctx context.Context, h hub.Handle) (int, error) {
	if s.pids == nil {
		return 0, errors.New("the sandboxes can't report init pids")
	}
	return s.pids.InitPid(ctx, s.o.Client, h)
}

// CleanupStaleSlots releases the slots, disks and per-runner volumes of
// runners this scaler does not know (left by a crash). Only names with this
// scaler's prefix are touched: volume bases may be shared. Call after Adopt.
func (s *Scaler) CleanupStaleSlots() {
	s.cleanupStaleVolumes()
	s.mu.Lock()
	s.cleanupStaleDisksLocked()
	s.mu.Unlock()
	if !s.o.JobVolumes.on() {
		return
	}
	names, err := s.o.JobVolumes.M.Slots()
	if err != nil {
		s.log.Warn("list job volume slots", "err", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range names {
		if strings.HasPrefix(n, s.o.NamePrefix) && s.runners[n] == nil {
			s.releaseSlots(n)
			s.log.Info("released stale job volume slots", "runner", n)
		}
	}
}

// WaitAttach waits for background attaches (shutdown, tests).
func (s *Scaler) WaitAttach() { s.bgWG.Wait() }
