// Package scaler keeps the number of ephemeral runner containers equal to
// min(max, min + assigned jobs) and cleans up after them. It is CI-agnostic:
// it consumes ci.Events from a ci.Pool (GitHub, later GitLab, ...).
package scaler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/ci"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/metrics"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
)

// Pool is the subset of ci.Pool the scaler needs.
type Pool interface {
	Accept(ctx context.Context, refs []string) error
	Register(ctx context.Context, runnerName string) (ci.Registration, error)
	Revoke(ctx context.Context, id string) error
}

// Options configures a Scaler.
type Options struct {
	Profile      string // config profile ("default" or aux name)
	ScaleSetName string // pool name (GitHub: scale set); part of the owner key
	MinRunners   int
	MaxRunners   int
	Template     runtime.Spec // Name and Env are filled per runner
	NamePrefix   string
	MaxLifetime  time.Duration
	IdleTimeout  time.Duration
	Logger       *slog.Logger
	Now          func() time.Time
	WaitRetry    time.Duration // delay before re-waiting on a broken wait stream (default 5s)
	Budget       *Budget       // shared cross-profile cap (nil = none)
	// JobVolumes are attached per job on JobStarted: "repo" (owner/repo) and/or
	// "workflow" (owner/repo/workflow file). Each runner gets a slot per volume.
	JobVolumes []*runtime.JobVolume
	Metrics    *metrics.Profile // nil = disabled
	// BudgetMetrics, if set, receives the global budget usage after each step.
	BudgetMetrics func(used int)
}

type runner struct {
	name      string
	id        string // container id
	regID     string // CI-system runner id from the registration (for Revoke)
	started   time.Time
	busy      bool
	busySince time.Time
}

// Scaler owns the set of runner containers for one scale set.
type Scaler struct {
	o    Options
	pool Pool
	rt   runtime.Runtime
	log  *slog.Logger

	// opMu serializes Scale and Tick so reconcile never overshoots.
	opMu    sync.Mutex
	mu      sync.Mutex
	runners map[string]*runner // by runner name
	desired int                // last TotalAssignedJobs seen
	wg      sync.WaitGroup
	// ctx for watcher goroutines; cancelled by Shutdown.
	bg     context.Context
	cancel context.CancelFunc
}

var _ ci.Handler = (*Scaler)(nil)

// New creates a Scaler. Call Adopt before the pool starts delivering events.
func New(o Options, pool Pool, rt runtime.Runtime) *Scaler {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Profile == "" {
		o.Profile = "default"
	}
	bg, cancel := context.WithCancel(context.Background())
	return &Scaler{o: o, pool: pool, rt: rt, log: o.Logger, runners: map[string]*runner{}, bg: bg, cancel: cancel}
}

// Adopt removes leftover containers from a previous daemon run. A runner container
// that survived a daemon restart may be mid-job, but the daemon no longer knows its
// JIT registration state, so the safe choice is: running leftovers are kept and
// watched (they exit on their own after their one job), exited ones are removed.
func (s *Scaler) Adopt(ctx context.Context) error {
	cs, err := s.rt.List(ctx, s.owner())
	if err != nil {
		return fmt.Errorf("list leftover runners: %w", err)
	}
	for _, c := range cs {
		if !c.Running {
			s.log.Info("removing exited leftover runner", "name", c.Name)
			_ = s.rt.Remove(ctx, c.ID, s.owner())
			continue
		}
		s.log.Info("adopting running leftover runner", "name", c.Name)
		s.o.Budget.Force()
		r := &runner{name: c.Name, id: c.ID, started: c.Created, busy: true, busySince: s.o.Now()}
		s.mu.Lock()
		s.runners[c.Name] = r
		s.mu.Unlock()
		s.watch(r)
	}
	return nil
}

// HandleEvent handles one pool event (demand and/or job lifecycle).
func (s *Scaler) HandleEvent(ctx context.Context, ev ci.Event) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if len(ev.Available) > 0 {
		refs := make([]string, 0, len(ev.Available))
		for _, o := range ev.Available {
			refs = append(refs, o.Ref)
		}
		if err := s.pool.Accept(ctx, refs); err != nil {
			return fmt.Errorf("accept jobs: %w", err)
		}
		s.o.Metrics.JobsAcquired(len(refs))
	}
	for _, j := range ev.Started {
		s.recordJobStarted(j)
		s.markBusy(j.Runner, j.Job.Name, j.Job.Owner+"/"+j.Job.Repository, j.Job.WorkflowRef)
		s.attachJobVolumes(ctx, j)
	}
	for _, j := range ev.Completed {
		s.log.Info("job completed", "runner", j.Runner, "job", j.Job.Name, "repo", j.Job.Repository, "result", j.Result)
		s.recordJobCompleted(j)
		s.retire(ctx, j.Runner, "job completed")
	}
	if ev.Demand >= 0 {
		s.mu.Lock()
		s.desired = ev.Demand
		s.mu.Unlock()
	}
	s.enforceTimeouts(ctx)
	err := s.reconcile(ctx)
	s.publishState()
	return err
}

func (s *Scaler) recordJobStarted(j ci.RunnerJob) {
	if s.o.Metrics == nil {
		return
	}
	var startup, queued time.Duration
	s.mu.Lock()
	if r, ok := s.runners[j.Runner]; ok && !r.busy {
		startup = s.o.Now().Sub(r.started)
	}
	s.mu.Unlock()
	if q, a := j.Job.QueuedAt, j.Job.AssignedAt; !q.IsZero() && !a.IsZero() && a.After(q) {
		queued = a.Sub(q)
	}
	s.o.Metrics.JobStarted(startup, queued)
}

func (s *Scaler) recordJobCompleted(j ci.RunnerJob) {
	if s.o.Metrics == nil {
		return
	}
	var d time.Duration
	s.mu.Lock()
	if r, ok := s.runners[j.Runner]; ok && r.busy && !r.busySince.IsZero() {
		d = s.o.Now().Sub(r.busySince)
	}
	s.mu.Unlock()
	s.o.Metrics.JobCompleted(j.Result, d)
}

// publishState exports current counts (and the shared budget) to metrics.
func (s *Scaler) publishState() {
	if s.o.Metrics == nil {
		return
	}
	s.mu.Lock()
	idle, busy := 0, 0
	for _, r := range s.runners {
		if r.busy {
			busy++
		} else {
			idle++
		}
	}
	s.mu.Unlock()
	s.o.Metrics.State(s.target(), idle, busy)
	if s.o.BudgetMetrics != nil {
		s.o.BudgetMetrics(s.o.Budget.Used())
	}
}

func (s *Scaler) target() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return min(s.o.MaxRunners, s.o.MinRunners+s.desired)
}

// reconcile starts runners until the target count is reached. Scale-down happens
// naturally: each runner exits after one job and idle runners are recycled.
func (s *Scaler) reconcile(ctx context.Context) error {
	want := s.target()
	for {
		s.mu.Lock()
		have := len(s.runners)
		s.mu.Unlock()
		if have >= want {
			return nil
		}
		if !s.o.Budget.TryAcquire() {
			// Global cap reached: GitHub keeps the job queued; we retry on the
			// next message/tick once another profile's runner is gone.
			s.log.Info("global runner cap reached, deferring", "have", have, "want", want, "globalUsed", s.o.Budget.Used())
			s.o.Metrics.CapDeferred()
			return nil
		}
		if err := s.startRunner(ctx); err != nil {
			s.o.Budget.Release()
			s.o.Metrics.RunnerStartFailed()
			return err
		}
		s.o.Metrics.RunnerStarted()
	}
}

func (s *Scaler) startRunner(ctx context.Context) error {
	name := s.o.NamePrefix + randHex(4)
	reg, err := s.pool.Register(ctx, name)
	if err != nil {
		return fmt.Errorf("register runner: %w", err)
	}
	revoke := func() {
		if reg.ID != "" {
			_ = s.pool.Revoke(context.WithoutCancel(ctx), reg.ID)
		}
	}
	spec := s.o.Template
	spec.Name = name
	spec.ScaleSet = s.o.ScaleSetName
	spec.Profile = s.o.Profile
	spec.Owner = s.owner()
	spec.JobSlots = nil
	for _, v := range s.o.JobVolumes {
		slot, err := v.PrepareSlot(name)
		if err != nil {
			s.releaseSlots(name)
			revoke()
			return fmt.Errorf("prepare %s volume slot: %w", v.Kind, err)
		}
		spec.JobSlots = append(spec.JobSlots, runtime.JobSlot{Kind: v.Kind, Slot: slot, Mount: v.Mount})
	}
	spec.Env = reg.Env
	id, err := s.rt.Start(ctx, spec)
	if err != nil {
		s.releaseSlots(name)
		// Unregister the runner so it doesn't linger as offline in the CI system.
		revoke()
		return fmt.Errorf("start runner container: %w", err)
	}
	r := &runner{name: name, id: id, started: s.o.Now(), regID: reg.ID}
	s.mu.Lock()
	s.runners[name] = r
	n := len(s.runners)
	s.mu.Unlock()
	s.log.Info("runner started", "name", name, "container", short(id), "runners", n)
	s.watch(r)
	return nil
}

// watch removes the container when the runner process exits on its own (normal
// end of an ephemeral runner, crash, or OOM).
func (s *Scaler) watch(r *runner) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			err := s.rt.Wait(s.bg, r.id)
			if s.bg.Err() != nil {
				return // shutting down
			}
			if err == nil {
				s.retire(s.bg, r.name, "container exited")
				return
			}
			// The wait stream broke (e.g. dockerd restarted with live-restore):
			// the container may still be running, so wait again.
			s.log.Warn("waiting for runner container failed, retrying", "name", r.name, "err", err)
			select {
			case <-s.bg.Done():
				return
			case <-time.After(s.retryDelay()):
			}
		}
	}()
}

func (s *Scaler) retryDelay() time.Duration {
	if s.o.WaitRetry > 0 {
		return s.o.WaitRetry
	}
	return 5 * time.Second
}

func (s *Scaler) markBusy(name, job, repo, workflowRef string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runners[name]; ok {
		r.busy = true
		r.busySince = s.o.Now()
		s.log.Info("job started", "runner", name, "job", job, "repo", repo, "workflowRef", workflowRef)
	}
}

// jobKey returns the directory key of a per-job volume for a job.
func jobKey(kind string, j ci.Job) ([]string, error) {
	switch kind {
	case "repo":
		return []string{j.Owner, j.Repository}, nil
	case "workflow":
		return runtime.WorkflowKey(j.Owner, j.Repository, j.WorkflowRef)
	}
	return nil, fmt.Errorf("unknown job volume kind %q", kind)
}

// attachJobVolumes mounts each per-job volume's directory into the runner that
// started the job. On failure the job still starts, but the in-image
// job-started hook fails it with a clear message instead of letting it write
// into an empty placeholder.
func (s *Scaler) attachJobVolumes(ctx context.Context, rj ci.RunnerJob) {
	j := struct {
		RunnerName     string
		JobWorkflowRef string
		job            ci.Job
	}{rj.Runner, rj.Job.WorkflowRef, rj.Job}
	if len(s.o.JobVolumes) == 0 {
		return
	}
	s.mu.Lock()
	r, ok := s.runners[j.RunnerName]
	s.mu.Unlock()
	if !ok {
		return
	}
	pid, err := s.rt.Pid(ctx, r.id)
	for _, v := range s.o.JobVolumes {
		if err != nil {
			s.log.Error(v.Kind+" volume NOT attached; the job will fail its volume check", "runner", j.RunnerName, "err", err)
			s.o.Metrics.VolumeAttach(v.Kind, false)
			continue
		}
		key, kerr := jobKey(v.Kind, j.job)
		if kerr != nil {
			s.log.Error(v.Kind+" volume NOT attached; the job will fail its volume check", "runner", j.RunnerName,
				"workflowRef", j.JobWorkflowRef, "err", kerr)
			s.o.Metrics.VolumeAttach(v.Kind, false)
			continue
		}
		dir, aerr := v.Attach(j.RunnerName, key, pid)
		if aerr != nil {
			s.log.Error(v.Kind+" volume NOT attached; the job will fail its volume check", "runner", j.RunnerName,
				"key", strings.Join(key, "/"), "err", aerr)
			s.o.Metrics.VolumeAttach(v.Kind, false)
			continue
		}
		s.o.Metrics.VolumeAttach(v.Kind, true)
		s.log.Info(v.Kind+" volume attached", "runner", j.RunnerName, "key", strings.Join(key, "/"), "dir", dir)
	}
}

func (s *Scaler) releaseSlots(name string) {
	for _, v := range s.o.JobVolumes {
		if err := v.Release(name); err != nil {
			s.log.Warn("release "+v.Kind+" volume slot failed", "name", name, "err", err)
		}
	}
}

// CleanupStaleSlots releases volume slots of runners this scaler does not know
// (left by a crash). Only slots with this profile's name prefix are touched,
// since volume bases may be shared between profiles. Call after Adopt.
func (s *Scaler) CleanupStaleSlots() {
	for _, v := range s.o.JobVolumes {
		names, err := v.Slots()
		if err != nil {
			s.log.Warn("list "+v.Kind+" volume slots", "err", err)
			continue
		}
		for _, n := range names {
			if !strings.HasPrefix(n, s.o.NamePrefix) {
				continue
			}
			s.mu.Lock()
			_, live := s.runners[n]
			s.mu.Unlock()
			if !live {
				_ = v.Release(n)
				s.log.Info("released stale "+v.Kind+" volume slot", "runner", n)
			}
		}
	}
}

// retire removes a runner's container and forgets it. Idempotent.
func (s *Scaler) retire(ctx context.Context, name, why string) {
	s.mu.Lock()
	r, ok := s.runners[name]
	if ok {
		delete(s.runners, name)
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	s.o.Budget.Release()
	if err := s.rt.Remove(context.WithoutCancel(ctx), r.id, s.owner()); err != nil {
		s.log.Warn("remove runner container failed", "name", name, "err", err)
	}
	s.releaseSlots(name)
	if !r.busy && r.regID != "" {
		// Never got a job: make sure the CI system forgets the registration.
		_ = s.pool.Revoke(context.WithoutCancel(ctx), r.regID)
	}
	s.o.Metrics.RunnerRemoved(reasonLabel(why))
	s.log.Info("runner removed", "name", name, "reason", why)
}

// enforceTimeouts kills runners that outlived MaxLifetime and recycles idle runners
// above MinRunners that waited longer than IdleTimeout.
func (s *Scaler) enforceTimeouts(ctx context.Context) {
	now := s.o.Now()
	var kill []string
	s.mu.Lock()
	idle := 0
	for _, r := range s.runners {
		if !r.busy {
			idle++
		}
	}
	for name, r := range s.runners {
		switch {
		case now.Sub(r.started) > s.o.MaxLifetime:
			kill = append(kill, name)
		case !r.busy && now.Sub(r.started) > s.o.IdleTimeout && idle > s.o.MinRunners:
			kill = append(kill, name)
			idle--
		}
	}
	s.mu.Unlock()
	for _, n := range kill {
		s.log.Warn("runner timed out", "name", n)
		s.retire(ctx, n, "timeout")
	}
}

// Tick runs periodic housekeeping (timeouts + reconcile) independent of messages.
func (s *Scaler) Tick(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	defer s.publishState()
	s.enforceTimeouts(ctx)
	return s.reconcile(ctx)
}

// Count returns the current number of runners.
func (s *Scaler) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runners)
}

// Shutdown removes idle runners. Busy runners are left running so a daemon restart
// does not kill in-flight jobs; the next start adopts them (see Adopt). With
// killBusy=true every runner is removed and GitHub fails the running jobs.
func (s *Scaler) Shutdown(ctx context.Context, killBusy bool) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.cancel()
	s.wg.Wait() // watchers stop on s.bg cancel; nothing else mutates runners now
	s.mu.Lock()
	var names []string
	for n, r := range s.runners {
		if killBusy || !r.busy {
			names = append(names, n)
		} else {
			s.log.Info("leaving busy runner running across restart", "name", n)
		}
	}
	s.mu.Unlock()
	for _, n := range names {
		s.retire(ctx, n, "shutdown")
	}
}

// reasonLabel maps free-text removal reasons to a small, fixed label set.
func reasonLabel(why string) string {
	switch why {
	case "job completed":
		return "job_completed"
	case "container exited":
		return "exited"
	case "timeout":
		return "timeout"
	case "shutdown":
		return "shutdown"
	}
	return "other"
}

func (s *Scaler) owner() string { return runtime.OwnerKey(s.o.Profile, s.o.ScaleSetName) }

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
