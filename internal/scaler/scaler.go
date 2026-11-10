// Package scaler keeps the number of ephemeral runner containers equal to
// min(max, min + assigned jobs) and cleans up after them. It is CI-agnostic:
// it consumes ci.Events from a ci.Pool (GitHub, later GitLab, ...).
package scaler

import (
	"context"
	"crypto/rand"
	"encoding/base64"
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

// JobInfo identifies the job a runner is running (labels for resource metrics).
type JobInfo struct {
	Repo     string // owner/repo
	Workflow string // workflow file name (e.g. ci.yml), "" if unknown
	Job      string // job display name
	RunID    string // CI-system job id (GitHub: jobId, a UUID)
	// WorkflowRunID: the run the job belongs to (GitHub: workflowRunId, the
	// number in /actions/runs/<id>); Event: what triggered it.
	WorkflowRunID string `json:",omitempty"`
	Event         string `json:",omitempty"`
}

// RunnerInfo is a snapshot of one tracked runner (for resource metrics).
type RunnerInfo struct {
	Name      string
	Container string
	Busy      bool
	Started   time.Time
	Job       JobInfo
}

// Runners returns a snapshot of all tracked runners.
func (s *Scaler) Runners() []RunnerInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RunnerInfo, 0, len(s.runners))
	for _, r := range s.runners {
		out = append(out, RunnerInfo{Name: r.name, Container: r.id, Busy: r.busy, Started: r.started, Job: r.job})
	}
	return out
}

// OnRetire, if set, is called once per runner after its container is
// confirmed gone (resource metrics: final sample, per-job summary).
type RetireHook func(RunnerInfo)

// RegistryCache is the registry cache control client the scaler needs (rfc
// GHA-006). nil = no registry cache.
type RegistryCache interface {
	Register(ctx context.Context, token string) error
	Unregister(ctx context.Context, token string) error
	Sync(ctx context.Context, tokens []string) error
}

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
	// AssignGrace: on Shutdown, idle runners younger than this are left
	// running (a job may be assigned but not yet reported). Default 2m.
	AssignGrace time.Duration
	// RemoveTimeout bounds one container removal attempt (default 30s).
	RemoveTimeout time.Duration
	// RemoveRetry is the first retry delay after a failed removal; it doubles
	// up to 5 minutes (default 10s).
	RemoveRetry time.Duration
	Budget      *Budget // shared cross-profile cap (nil = none)
	// Ledger books each runner's Need against host capacity across all
	// profiles (rfc GHA-011; nil or zero Need = no admission).
	Ledger   *Ledger
	Need     Capacity
	Priority int
	MaxWait  time.Duration // waiting for room longer: warning + metric (0 = never)
	// JobVolumes are attached per job on JobStarted: "repo" (owner/repo) and/or
	// "workflow" (owner/repo/workflow file). Each runner gets a slot per volume.
	JobVolumes []*runtime.JobVolume
	Metrics    *metrics.Profile // nil = disabled
	// BudgetMetrics, if set, receives the global budget usage after each step.
	BudgetMetrics func(used int)
	// RegistryCache: registry cache control client and what runners get. Runners
	// start even if the registry cache can't be reached (they fall back to upstream).
	RegistryCache   RegistryCache
	CacheURL        string
	CacheRegistries []string
	// BeforeRemove, if set, is called with the runner snapshot right before
	// its container is removed (last chance to read its cgroup and disk).
	BeforeRemove RetireHook
	// Jobs persists runner -> job across daemon restarts (nil = memory only).
	Jobs *JobStore
	// PrepReadDelay bounds how long to wait for the container's job-started
	// hook mark before reporting prep phases (default 20s).
	PrepReadDelay time.Duration
	// Disk, if set, gives each runner its own capped disk (runner.resources.max.diskMB):
	// Prepare before start (host dirs for /var/lib/docker and the work dir),
	// Release after the container is confirmed gone (rfc GHA-009).
	Disk RunnerDisk
}

// RunnerDisk provisions per-runner disk images.
type RunnerDisk interface {
	Prepare(name string) (dockerDir, workDir string, err error)
	Release(name string) error
}

type runner struct {
	name       string
	id         string // container id
	regID      string // CI-system runner id from the registration (for Revoke)
	cacheToken string // registry cache token ("" = none)
	job        JobInfo
	started    time.Time
	busy       bool
	busySince  time.Time
	phases     Phases // prep timeline (rfc: prep metrics)

	// Retirement (rfc GHA-005). A runner stays in the map, keeping its budget
	// slot, until its container is confirmed gone. retiring marks an attempt in
	// flight (only one at a time); pending means the last attempt failed and
	// Tick retries it at nextTry.
	retiring bool
	pending  bool
	why      string
	attempts int
	nextTry  time.Time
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
	// online is true while the CI session is up; without it no runner can be
	// registered, so reconcile only starts runners when online (rfc GHA-004).
	online bool
	wg     sync.WaitGroup
	// ctx for watcher goroutines; cancelled by Shutdown.
	bg     context.Context
	cancel context.CancelFunc
	// admission (rfc GHA-011): since when this profile waits for room, and
	// whether maxWait was already reported for this wait.
	waitSince time.Time
	overdue   bool
	lastShort string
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
	if o.RemoveTimeout <= 0 {
		o.RemoveTimeout = 30 * time.Second
	}
	if o.RemoveRetry <= 0 {
		o.RemoveRetry = 10 * time.Second
	}
	bg, cancel := context.WithCancel(context.Background())
	return &Scaler{o: o, pool: pool, rt: rt, log: o.Logger, runners: map[string]*runner{}, bg: bg, cancel: cancel, online: true}
}

// Adopt takes over leftover containers from a previous daemon process. Call it
// once per Scaler, before events flow; the Scaler then lives for the whole
// profile lifetime, across CI session reconnects (rfc GHA-004). A runner
// container that survived a daemon restart may be mid-job, but the daemon no
// longer knows its JIT registration state, so the safe choice is: running
// leftovers are kept and watched (they exit on their own after their one job),
// exited ones are removed (and retried like any other removal if that fails).
// Already-tracked runners are skipped, so a repeated call is harmless.
func (s *Scaler) Adopt(ctx context.Context) error {
	cs, err := s.rt.List(ctx, s.owner())
	if err != nil {
		return fmt.Errorf("list leftover runners: %w", err)
	}
	for _, c := range cs {
		s.mu.Lock()
		_, known := s.runners[c.Name]
		s.mu.Unlock()
		if known {
			continue
		}
		r := &runner{name: c.Name, id: c.ID, started: c.Created, busy: true, busySince: s.o.Now(), cacheToken: c.CacheToken}
		if j, ok := s.o.Jobs.get(c.Name); ok {
			r.job = j
		}
		s.o.Budget.Force(s.slot(c.Name))
		s.o.Ledger.Force(s.slot(c.Name), s.o.Need)
		if r.cacheToken != "" && s.o.RegistryCache != nil && c.Running {
			if err := s.o.RegistryCache.Register(ctx, r.cacheToken); err != nil {
				s.log.Warn("re-register adopted runner with registry cache failed; it pulls directly until the next sync", "name", c.Name, "err", err)
			}
		}
		s.mu.Lock()
		s.runners[c.Name] = r
		s.mu.Unlock()
		if !c.Running {
			s.log.Info("removing exited leftover runner", "name", c.Name)
			s.retire(ctx, c.Name, "leftover")
			continue
		}
		s.log.Info("adopting running leftover runner", "name", c.Name)
		s.watch(r)
	}
	keep := map[string]bool{}
	s.mu.Lock()
	for n := range s.runners {
		keep[n] = true
	}
	s.mu.Unlock()
	s.o.Jobs.prune(keep)
	return nil
}

// SetOnline tells the scaler whether the CI session is up. While offline,
// reconcile starts no runners (registration needs the session); timeouts and
// pending removals are still handled by Tick.
func (s *Scaler) SetOnline(on bool) {
	s.mu.Lock()
	s.online = on
	s.mu.Unlock()
}

// cacheEnabled reports whether runners of this scaler use the registry cache.
func (s *Scaler) cacheEnabled() bool {
	return s.o.RegistryCache != nil && s.o.CacheURL != "" && len(s.o.CacheRegistries) > 0
}

// CacheTokens returns the registry cache tokens of all tracked runners (for a
// process-wide re-sync after a registry cache restart).
func (s *Scaler) CacheTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.runners {
		if r.cacheToken != "" {
			out = append(out, r.cacheToken)
		}
	}
	return out
}

// slot is the budget key of a runner of this scaler.
func (s *Scaler) slot(name string) string { return s.owner() + "/" + name }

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
		s.notePrep(j)
		s.markBusy(j.Runner, j.Job.Name, j.Job.Owner+"/"+j.Job.Repository, j.Job.WorkflowRef)
		s.setJob(j)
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

// runOf: exemplar labels of a job (rfc GHA-013).
func runOf(j ci.RunnerJob) metrics.Run {
	return metrics.Run{WorkflowRunID: j.Job.RunID, Runner: j.Runner, Event: j.Job.Event}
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
	s.o.Metrics.JobStarted(startup, queued, runOf(j))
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
	s.o.Metrics.JobCompleted(j.Result, d, runOf(j))
}

// publishState exports current counts (and the shared budget) to metrics.
func (s *Scaler) publishState() {
	if s.o.Metrics == nil {
		return
	}
	s.mu.Lock()
	idle, busy, pending := 0, 0, 0
	for _, r := range s.runners {
		switch {
		case r.pending:
			pending++
		case r.busy:
			busy++
		default:
			idle++
		}
	}
	s.mu.Unlock()
	s.o.Metrics.State(s.target(), idle, busy)
	s.o.Metrics.PendingRemoval(pending)
	if s.o.BudgetMetrics != nil {
		s.o.BudgetMetrics(s.o.Budget.Used())
	}
}

func (s *Scaler) target() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return min(s.o.MaxRunners, s.o.MinRunners+s.desired)
}

// reconcile starts runners until the target count is reached. Every tracked
// runner counts, including ones whose removal is still pending: a container
// that may still be running never makes room for a replacement (rfc GHA-005).
// Scale-down happens naturally: each runner exits after one job and idle
// runners are recycled.
func (s *Scaler) reconcile(ctx context.Context) error {
	want := s.target()
	for {
		s.mu.Lock()
		have, online := len(s.runners), s.online
		s.mu.Unlock()
		if have >= want || !online {
			if have >= want {
				s.o.Ledger.Withdraw(s.ledgerKey())
				s.noteAdmitted()
			}
			return nil
		}
		name := s.o.NamePrefix + randHex(4)
		if refused := s.o.Ledger.TryBook(s.ledgerKey(), s.slot(name), s.o.Need, s.o.Priority); refused != nil {
			// No room for this profile's min: GitHub keeps the job queued; we
			// retry on the next message/tick once another runner is gone.
			s.deferAdmission(refused, have, want)
			return nil
		}
		waitedFrom := s.waitSince
		s.noteAdmitted()
		if !s.o.Budget.TryAcquire(s.slot(name)) {
			s.o.Ledger.Release(s.slot(name))
			// Global cap reached: GitHub keeps the job queued; we retry on the
			// next message/tick once another profile's runner is gone.
			s.log.Info("global runner cap reached, deferring", "have", have, "want", want, "globalUsed", s.o.Budget.Used())
			s.o.Metrics.CapDeferred()
			return nil
		}
		if err := s.startRunner(ctx, name, waitedFrom); err != nil {
			s.o.Budget.Release(s.slot(name))
			s.o.Ledger.Release(s.slot(name))
			s.o.Metrics.RunnerStartFailed()
			return err
		}
		s.o.Metrics.RunnerStarted()
	}
}

func (s *Scaler) startRunner(ctx context.Context, name string, waitedFrom time.Time) error {
	ph := Phases{Decided: s.o.Now(), WaitedFrom: waitedFrom}
	reg, err := s.pool.Register(ctx, name)
	if err != nil {
		return fmt.Errorf("register runner: %w", err)
	}
	ph.Registered = s.o.Now()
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
	if s.o.Disk != nil {
		dd, wd, err := s.o.Disk.Prepare(name)
		if err != nil {
			s.releaseSlots(name)
			revoke()
			return fmt.Errorf("prepare runner disk: %w", err)
		}
		spec.DiskDocker, spec.DiskWork = dd, wd
	}
	releaseDisk := func() {
		if s.o.Disk != nil {
			if err := s.o.Disk.Release(name); err != nil {
				s.log.Warn("release runner disk", "name", name, "err", err)
			}
		}
	}
	var cacheToken string
	if s.cacheEnabled() {
		cacheToken = randToken()
		// Register before the container starts so its first pull is served.
		// A failure only means this runner pulls directly (registry cache fallback).
		if err := s.o.RegistryCache.Register(ctx, cacheToken); err != nil {
			s.log.Warn("registry cache unreachable; runner pulls directly", "name", name, "err", err)
		}
		spec.RegistryCache = runtime.CacheSpec{URL: s.o.CacheURL, Token: cacheToken, Registries: s.o.CacheRegistries}
	}
	ph.Prepared = s.o.Now()
	id, err := s.rt.Start(ctx, spec)
	if err != nil {
		s.releaseSlots(name)
		releaseDisk()
		if cacheToken != "" {
			_ = s.o.RegistryCache.Unregister(context.WithoutCancel(ctx), cacheToken)
		}
		// Unregister the runner so it doesn't linger as offline in the CI system.
		revoke()
		return fmt.Errorf("start runner container: %w", err)
	}
	ph.Started = s.o.Now()
	r := &runner{name: name, id: id, started: ph.Started, regID: reg.ID, cacheToken: cacheToken, phases: ph}
	s.mu.Lock()
	s.runners[name] = r
	n := len(s.runners)
	s.mu.Unlock()
	s.log.Info("runner started", "name", name, "container", short(id), "runners", n,
		"register", ph.Registered.Sub(ph.Decided).Round(time.Millisecond), "prepare", ph.Prepared.Sub(ph.Registered).Round(time.Millisecond),
		"container", ph.Started.Sub(ph.Prepared).Round(time.Millisecond))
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

// assignGrace: how long after start an idle runner may still receive a job
// assignment we haven't heard about (default 2m).
func (s *Scaler) assignGrace() time.Duration {
	if s.o.AssignGrace > 0 {
		return s.o.AssignGrace
	}
	return 2 * time.Minute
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

func (s *Scaler) setJob(j ci.RunnerJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runners[j.Runner]; ok {
		r.job = JobInfo{Repo: j.Job.Owner + "/" + j.Job.Repository, Workflow: workflowFile(j.Job.WorkflowRef), Job: j.Job.Name, RunID: j.Job.ID,
			WorkflowRunID: j.Job.RunID, Event: j.Job.Event}
		s.o.Jobs.put(j.Runner, r.job)
	}
}

// workflowFile extracts "ci.yml" from "owner/repo/.github/workflows/ci.yml@refs/heads/main".
func workflowFile(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

// notePrep marks the job as started and, shortly after (the job-started hook
// runs once the runner has fetched the job), reads the container's phases
// and reports the full prep timeline once per runner.
func (s *Scaler) notePrep(j ci.RunnerJob) {
	name := j.Runner
	s.mu.Lock()
	r, ok := s.runners[name]
	if !ok || !r.phases.JobStarted.IsZero() {
		s.mu.Unlock()
		return
	}
	r.phases.JobStarted = s.o.Now()
	r.phases.Queued, r.phases.PoolAssigned, r.phases.RunnerAssigned = j.Job.QueuedAt, j.Job.PoolAssignedAt, j.Job.AssignedAt
	id := r.id
	s.mu.Unlock()
	delay := s.o.PrepReadDelay
	if delay == 0 {
		delay = 20 * time.Second
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		// poll until the hook marked job_ready (or give up after ~delay)
		deadline := time.Now().Add(delay)
		var ph Phases
		for {
			s.mu.Lock()
			r, ok := s.runners[name]
			if ok {
				ph = r.phases
			}
			s.mu.Unlock()
			if !ok {
				return
			}
			ctx, cancel := context.WithTimeout(s.bg, 5*time.Second)
			b, err := s.rt.ReadFile(ctx, id, "/run/gha-phases")
			cancel()
			if err == nil {
				ParseContainerPhases(strings.NewReader(string(b)), &ph)
			}
			if !ph.JobReady.IsZero() || time.Now().After(deadline) {
				break
			}
			select {
			case <-s.bg.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
		d, total := ph.Durations()
		s.o.Metrics.Prep(d, total, runOf(j))
		s.log.Info("runner prep", "runner", name, "job", j.Job.Name, "phases", ph.Summary())
	}()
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

// retire removes a runner's container; only after the runtime confirms the
// container is gone does it forget the runner, release its budget slot, its
// volume slots and (if it never ran a job) its CI registration (rfc GHA-005).
// If removal fails, the runner stays tracked as pending removal, keeps its
// capacity and is retried by Tick with backoff. Idempotent and safe to call
// concurrently: only one attempt per runner is in flight at a time.
func (s *Scaler) retire(ctx context.Context, name, why string) {
	s.mu.Lock()
	r, ok := s.runners[name]
	if !ok || r.retiring {
		s.mu.Unlock()
		return
	}
	r.retiring = true
	if r.why == "" {
		r.why = why // first reason wins (metrics label)
	}
	id, regID, neverBusy, cacheToken := r.id, r.regID, !r.busy, r.cacheToken
	info := RunnerInfo{Name: r.name, Container: r.id, Busy: r.busy, Started: r.started, Job: r.job}
	first := r.attempts == 0
	s.mu.Unlock()
	if first && s.o.BeforeRemove != nil {
		s.o.BeforeRemove(info)
	}

	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.o.RemoveTimeout)
	err := s.rt.Remove(rctx, id, s.owner())
	cancel()

	s.mu.Lock()
	r.retiring = false
	if err != nil {
		r.pending = true
		r.attempts++
		delay := s.o.RemoveRetry << min(r.attempts-1, 5)
		r.nextTry = s.o.Now().Add(min(delay, 5*time.Minute))
		attempts, next, reason := r.attempts, r.nextTry, r.why
		s.mu.Unlock()
		s.o.Metrics.RemoveFailed()
		s.log.Warn("remove runner container failed; keeping its slot and retrying", "name", name, "reason", reason,
			"attempt", attempts, "retryAt", next.Format(time.RFC3339), "err", err)
		return
	}
	delete(s.runners, name)
	why = r.why
	s.mu.Unlock()
	s.o.Jobs.drop(name)

	s.o.Budget.Release(s.slot(name))
	s.o.Ledger.Release(s.slot(name))
	s.releaseSlots(name)
	if s.o.Disk != nil {
		if err := s.o.Disk.Release(name); err != nil {
			s.log.Warn("release runner disk image", "name", name, "err", err)
		}
	}
	if cacheToken != "" && s.o.RegistryCache != nil {
		// Drops the runner's relayed credentials and grants. A failure is
		// harmless: the next periodic sync removes the token.
		if err := s.o.RegistryCache.Unregister(context.WithoutCancel(ctx), cacheToken); err != nil {
			s.log.Debug("unregister runner from registry cache", "name", name, "err", err)
		}
	}
	if neverBusy && regID != "" {
		// Never got a job: make sure the CI system forgets the registration.
		_ = s.pool.Revoke(context.WithoutCancel(ctx), regID)
	}
	s.o.Metrics.RunnerRemoved(reasonLabel(why))
	s.log.Info("runner removed", "name", name, "reason", why)
}

// retryPendingRemovals retries failed removals whose backoff has elapsed.
func (s *Scaler) retryPendingRemovals(ctx context.Context) {
	now := s.o.Now()
	var due []string
	s.mu.Lock()
	for n, r := range s.runners {
		if r.pending && !r.retiring && !now.Before(r.nextTry) {
			due = append(due, n)
		}
	}
	s.mu.Unlock()
	for _, n := range due {
		s.retire(ctx, n, "")
	}
}

// enforceTimeouts kills runners that outlived MaxLifetime and recycles idle runners
// above MinRunners that waited longer than IdleTimeout.
func (s *Scaler) enforceTimeouts(ctx context.Context) {
	now := s.o.Now()
	var kill []string
	s.mu.Lock()
	idle := 0
	for _, r := range s.runners {
		if !r.busy && !r.pending && !r.retiring {
			idle++
		}
	}
	for name, r := range s.runners {
		if r.pending || r.retiring {
			continue // already being removed
		}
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
	s.retryPendingRemovals(ctx)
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
// Runners whose removal fails here, or was already pending, keep their
// container and owner labels, so the next process start finds them via Adopt
// and retries.
func (s *Scaler) Shutdown(ctx context.Context, killBusy bool) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	// a stopped profile must not keep other profiles waiting for its claim
	s.o.Ledger.Withdraw(s.ledgerKey())
	s.cancel()
	s.wg.Wait() // watchers stop on s.bg cancel; nothing else mutates runners now
	s.mu.Lock()
	var names []string
	now := s.o.Now()
	for n, r := range s.runners {
		switch {
		case killBusy || r.pending:
			names = append(names, n)
		case r.busy:
			s.log.Info("leaving busy runner running across restart", "name", n)
		case now.Sub(r.started) < s.assignGrace():
			// Idle as far as we know, but the CI system may already have
			// assigned it a job whose "started" message is still in flight;
			// removing it would fail that job. The next process adopts it
			// (it exits by itself after its job, or is recycled by the idle
			// timeout).
			s.log.Info("leaving young runner running across restart (job may be in flight)", "name", n)
		default:
			names = append(names, n)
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

// randToken returns a 256-bit URL-safe random token (runner registry cache token).
func randToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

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
	if s.o.MaxWait > 0 && !s.overdue && now.Sub(s.waitSince) >= s.o.MaxWait {
		s.overdue = true
		s.log.Warn("waiting for room longer than runner.resources.maxWait", "waiting", now.Sub(s.waitSince).Round(time.Second),
			"maxWait", s.o.MaxWait, "need", r.Need.String(), "free", r.Free.String())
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
