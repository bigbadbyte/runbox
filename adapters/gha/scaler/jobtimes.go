package scaler

import (
	"bytes"
	"context"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// Run identifies the job behind an observation (gha-scaleset's exemplar
// labels, rfc GHA-013).
type Run struct {
	WorkflowRunID, Runner, Event string
}

func runOf(j ci.RunnerJob) Run {
	return Run{WorkflowRunID: j.Job.RunID, Runner: j.Runner, Event: j.Job.Event}
}

// JobRecorder is an optional Recorder part: job timings (gha-scaleset
// jobs_acquired_total, runner_startup_seconds, job_queue_seconds,
// job_duration_seconds with exemplars, runner_prep_*). A Recorder that has
// it gets JobCompletedRun instead of JobCompleted.
type JobRecorder interface {
	JobsAcquired(n int)
	JobTimes(startup, queued time.Duration, run Run)
	JobCompletedRun(result string, d time.Duration, run Run)
	Prep(phases map[string]time.Duration, total time.Duration, run Run)
}

// AdmissionRecorder is an optional Recorder part: deferred starts and
// waits for room (gha-scaleset admission_deferred_total,
// global_cap_deferrals_total, admission_wait_seconds).
type AdmissionRecorder interface {
	AdmissionDeferred(resource string)
	CapDeferred()
	AdmissionWait(d time.Duration)
}

type nopJobRecorder struct{}

func (nopJobRecorder) JobsAcquired(int)                                  {}
func (nopJobRecorder) JobTimes(time.Duration, time.Duration, Run)        {}
func (nopJobRecorder) JobCompletedRun(string, time.Duration, Run)        {}
func (nopJobRecorder) Prep(map[string]time.Duration, time.Duration, Run) {}

type nopAdmissionRecorder struct{}

func (nopAdmissionRecorder) AdmissionDeferred(string)    {}
func (nopAdmissionRecorder) CapDeferred()                {}
func (nopAdmissionRecorder) AdmissionWait(time.Duration) {}

func (s *Scaler) jrec() (JobRecorder, bool) {
	if j, ok := s.o.Recorder.(JobRecorder); ok {
		return j, true
	}
	return nopJobRecorder{}, false
}

func (s *Scaler) arec() AdmissionRecorder {
	if a, ok := s.o.Recorder.(AdmissionRecorder); ok {
		return a
	}
	return nopAdmissionRecorder{}
}

// jobTimesLocked records a started job's startup (runner created -> job
// started, warm runners included) and queue time (GitHub's timestamps).
func (s *Scaler) jobTimesLocked(r *runner, j ci.RunnerJob) {
	startup := s.o.Now().Sub(r.started)
	var queued time.Duration
	if q, a := j.Job.QueuedAt, j.Job.AssignedAt; !q.IsZero() && !a.IsZero() && a.After(q) {
		queued = a.Sub(q)
	}
	jr, _ := s.jrec()
	jr.JobTimes(startup, queued, runOf(j))
}

// jobCompleted records a completed job (with its run, if the recorder
// takes it).
func (s *Scaler) jobCompleted(j ci.RunnerJob, d time.Duration) {
	if jr, ok := s.jrec(); ok {
		jr.JobCompletedRun(j.Result, d, runOf(j))
		return
	}
	s.o.Recorder.JobCompleted(j.Result, d)
}

// DefaultPrepReadDelay bounds the wait for the image's job_ready mark
// (gha-scaleset's).
const DefaultPrepReadDelay = 20 * time.Second

// prepPoll is how often the phases file is read while waiting.
const prepPoll = 500 * time.Millisecond

// notePrepLocked marks r's job as started and reads the image's phases in
// the background until job_ready (or PrepReadDelay), then reports the
// runner's prep timeline once (gha-scaleset notePrep).
func (s *Scaler) notePrepLocked(ctx context.Context, r *runner, j ci.RunnerJob) {
	if !r.phases.JobStarted.IsZero() {
		return
	}
	r.phases.JobStarted = s.o.Now()
	r.phases.Queued, r.phases.PoolAssigned, r.phases.RunnerAssigned = j.Job.QueuedAt, j.Job.PoolAssignedAt, j.Job.AssignedAt
	if s.files == nil {
		return
	}
	ph, h, name := r.phases, r.handle, r.name
	delay := s.o.PrepReadDelay
	if delay <= 0 {
		delay = DefaultPrepReadDelay
	}
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		if s.readPhases(context.WithoutCancel(ctx), name, h, &ph, time.Now().Add(delay)) {
			s.reportPrep(ph, j)
		}
	}()
}

// readPhases polls the phases file into ph until job_ready or deadline;
// false if the runner is gone or the scaler shut down meanwhile.
func (s *Scaler) readPhases(ctx context.Context, name string, h hub.Handle, ph *Phases, deadline time.Time) bool {
	for {
		if !s.tracked(name) {
			return false
		}
		rctx, cancel := context.WithTimeout(ctx, readTimeout)
		b, err := s.files.ReadFile(rctx, s.o.Client, h, PhasesFile)
		cancel()
		if err == nil {
			ParseContainerPhases(bytes.NewReader(b), ph)
		}
		if !ph.JobReady.IsZero() || time.Now().After(deadline) {
			return true
		}
		select {
		case <-s.quit:
			return false
		case <-time.After(prepPoll):
		}
	}
}

func (s *Scaler) tracked(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runners[name] != nil
}

func (s *Scaler) reportPrep(ph Phases, j ci.RunnerJob) {
	d, total := ph.Durations()
	jr, _ := s.jrec()
	jr.Prep(d, total, runOf(j))
	s.log.Info("runner prep", "runner", j.Runner, "job", j.Job.Name, "phases", ph.Summary())
}
