// Package scaler turns CI demand into runner sandboxes on the sandbox hub
// (RFC 061; ported from gha-scaleset internal/scaler). It owns the
// CI-side decisions: how many runners, their registrations, when an idle
// one goes, and revoking registrations that never ran a job. The hub owns
// the sandboxes: admission, quotas, the max lifetime, and removal when a
// runner's init exits.
package scaler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/rundisk"
	"github.com/bigbadbyte/runbox/hub"
)

// Pool is the part of ci.Pool the scaler uses.
type Pool interface {
	Accept(ctx context.Context, refs []string) error
	Register(ctx context.Context, runnerName string) (ci.Registration, error)
	Revoke(ctx context.Context, id string) error
}

// Sandboxes is the part of hub.Service the scaler uses.
type Sandboxes interface {
	Create(ctx context.Context, client string, j hub.Job) (hub.Handle, hub.Resolved, error)
	Delete(ctx context.Context, client string, h hub.Handle) error
	List(ctx context.Context, client string) ([]hub.SandboxInfo, error)
	Events(ctx context.Context, client string) (<-chan hub.Event, error)
}

// Options configure one scale set's scaler.
type Options struct {
	Client     string // hub client name
	Profile    string // hub profile the runners use
	NamePrefix string // runner names: NamePrefix + 8 hex digits
	Contract   string // runner image contract (e.g. github/v1)
	MinRunners int    // idle runners kept warm
	MaxRunners int    // runners at most
	// IdleTimeout removes a runner that has had no job this long, while
	// more than MinRunners are idle; 0 = never.
	IdleTimeout time.Duration
	// JobTimeout removes a busy runner whose job has run this long; 0 = never.
	JobTimeout time.Duration
	// StartTimeout replaces a runner whose image hasn't reported its runner
	// process started (runner_start in PhasesFile) this long after
	// creation; 0 = off. Needs a Sandboxes that is also a FileReader.
	StartTimeout time.Duration
	// Jobs persists runner -> job across restarts (nil = memory only).
	Jobs *JobStore
	// AssignGrace: on Shutdown, idle runners younger than this stay running
	// (a job may be assigned whose "started" message is still in flight);
	// the next process adopts them. 0 = DefaultAssignGrace.
	AssignGrace time.Duration
	Logger      *slog.Logger
	Now         func() time.Time // nil = time.Now
	// ResetKept drops the runners' kept state (runner.sticky) after a
	// failure it may have caused: a failed create, or a runner removed for
	// the start or job timeout. nil = no kept state.
	ResetKept func(context.Context) error
	// KillBusyOnExit: Run's shutdown also removes busy runners
	// (-kill-busy-on-exit); see Shutdown.
	KillBusyOnExit bool
	// RemoveTimeout bounds one removal attempt (a failed one is retried);
	// 0 = unbounded.
	RemoveTimeout time.Duration
	Recorder      Recorder // nil = no metrics
	// AdmissionTimeout: a start waiting for room longer than this warns
	// and counts (OverdueRecorder) once per wait; 0 = never.
	AdmissionTimeout time.Duration
	// Fits says how many more runners the host could admit now (-1 =
	// unlimited). Set, the scaler advertises what fits instead of
	// MaxRunners (gha-scaleset runner.resources.advertise: admittable).
	Fits func() int
	// Withdraw, if set, drops this pool's waiting claim for room once it
	// wants no more runners (target reached, or shutdown), so other
	// profiles aren't held back for it (gha-scaleset Ledger.Withdraw).
	Withdraw func()
	// Cache gives each runner its own registry cache token (zero = no cache).
	Cache Cache
	// OnChange, if set, is called after a runner started or is gone (the
	// DNS forwarder link re-syncs then). It must not block or call back.
	OnChange func()
	// JobVolumes: per-job volumes (zero = none). They need sandboxes that
	// report init pids (hub.Pider).
	JobVolumes JobVolumes
	// Disk, if set, gives each runner its own capped disk (gha-scaleset
	// runner.resources.max.diskMB): prepared before its sandbox, released
	// once it is gone. The hub profile binds its directories.
	Disk rundisk.Manager
	// Volumes are per-runner volumes (cloned volumes, rfc GHA-032):
	// prepared before the runner's sandbox, released once it is gone; the
	// hub profile binds them by the runner's name.
	Volumes []RunnerVolume
	// PrepReadDelay bounds the wait for the image's job_ready mark before
	// the prep timeline is reported; 0 = DefaultPrepReadDelay.
	PrepReadDelay time.Duration
	// ImageVersion, if set, gives a runner image's version label
	// (runner_image_info); nil = versions unknown.
	ImageVersion ImageVersions
	// BeforeRemove, if set, is called once per runner right before its
	// sandbox is removed, or when it is found gone (resource metrics: the
	// last cgroup and disk reading, the per-job summary). It runs under the
	// scaler's lock: it must not call back.
	BeforeRemove RunnerHook
}

// Recorder receives the scaler's counters (package metrics implements it).
// Removal reasons are the Reason* labels.
type Recorder interface {
	RunnerStarted()
	RunnerStartFailed()
	RunnerRemoved(reason string)
	RunnerRemoveFailed()
	JobStarted()
	JobCompleted(result string, d time.Duration)
}

// Removal reasons (gha-scaleset's label set).
const (
	ReasonJobCompleted = "job_completed"
	ReasonExited       = "exited"
	ReasonTimeout      = "timeout"
	ReasonJobTimeout   = "job_timeout"
	ReasonStartTimeout = "start_timeout"
	ReasonShutdown     = "shutdown"
	ReasonOther        = "other"
)

type nopRecorder struct{}

func (nopRecorder) RunnerStarted()                     {}
func (nopRecorder) RunnerStartFailed()                 {}
func (nopRecorder) RunnerRemoved(string)               {}
func (nopRecorder) RunnerRemoveFailed()                {}
func (nopRecorder) JobStarted()                        {}
func (nopRecorder) JobCompleted(string, time.Duration) {}

// DefaultAssignGrace is gha-scaleset's.
const DefaultAssignGrace = 2 * time.Minute

// nameHexLen is the random suffix length; hub names are at most 31 chars.
const nameHexLen = 8

// MaxPrefixLen is the longest NamePrefix that still fits a hub name.
const MaxPrefixLen = 31 - nameHexLen

func (o Options) validate() error {
	var errs []string
	if o.Client == "" || o.Profile == "" || o.Contract == "" {
		errs = append(errs, "client, profile and contract are required")
	}
	if o.NamePrefix == "" || len(o.NamePrefix) > MaxPrefixLen {
		errs = append(errs, fmt.Sprintf("name prefix %q must be 1-%d chars", o.NamePrefix, MaxPrefixLen))
	}
	if o.MaxRunners < 1 || o.MinRunners < 0 || o.MinRunners > o.MaxRunners {
		errs = append(errs, fmt.Sprintf("runners min %d max %d: want 0 <= min <= max, max >= 1", o.MinRunners, o.MaxRunners))
	}
	if len(errs) > 0 {
		return errors.New("scaler: " + strings.Join(errs, "; "))
	}
	return nil
}

// runner is one tracked runner sandbox.
type runner struct {
	name    string
	handle  hub.Handle
	backend string
	regID   string // CI registration id; "" for adopted runners (never revoked)
	// cacheToken is the runner's registry cache token ("" = none).
	cacheToken string
	started    time.Time
	busy       bool
	booted     bool      // the image reported runner_start (adopted: assumed)
	since      time.Time // busy since (adopted runners: since adoption, as in gha-scaleset)
	job        JobInfo
	pending    bool         // removal failed; Tick retries
	early      *earlyAttach // claim seen (early.go); nil = not yet
	why        string
	reason     string      // Reason* label of the removal
	phases     Phases      // prep timeline (phases.go)
	image      RunnerImage // runner_image_info (images.go)
	container  string      // backend id (runners.go); "" = not seen yet
	finished   bool        // BeforeRemove called
}

// Scaler keeps a scale set's runners at min(MaxRunners, MinRunners + demand).
type Scaler struct {
	o       Options
	pool    Pool
	sb      Sandboxes
	files   FileReader // sb, if it can read files
	pids    hub.Pider  // sb, if it reports init pids
	bgWG    sync.WaitGroup
	log     *slog.Logger
	mu      sync.Mutex // serialises HandleEvent, Tick, Adopt and event handling
	runners map[string]*runner
	desired int
	// advertised is the last Capacity answer; 0 = not advertising yet.
	advertised int
	online     bool
	wait       admWait   // a wait for room (admission.go)
	book       offerBook // accepted/assigned jobs not started yet (early.go)
	// results: gone runners whose refreshable volumes wait for the job's
	// result (volumes.go); quit ends those waits (Shutdown).
	results  map[string]chan string
	quit     chan struct{}
	quitOnce sync.Once
	// gated: why the last start was held back by a volume ("" = not).
	gated string
	// queueReason: why the last reconcile left wanted runners unstarted
	// ("" = it didn't); Stats.QueueReason.
	queueReason string
	cur         atomic.Pointer[Live] // live.go
}

// New returns a scaler; call Adopt, then Watch, before serving events.
func New(o Options, pool Pool, sb Sandboxes) (*Scaler, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.AssignGrace <= 0 {
		o.AssignGrace = DefaultAssignGrace
	}
	if o.Recorder == nil {
		o.Recorder = nopRecorder{}
	}
	files, _ := sb.(FileReader)
	if o.StartTimeout > 0 && files == nil {
		return nil, errors.New("scaler: the start timeout needs sandboxes that can read files")
	}
	pids, _ := sb.(hub.Pider)
	if o.JobVolumes.on() && pids == nil {
		return nil, errors.New("scaler: per-job volumes need sandboxes that report init pids")
	}
	s := &Scaler{o: o, pool: pool, sb: sb, files: files, pids: pids, log: o.Logger, runners: map[string]*runner{},
		results: map[string]chan string{}, quit: make(chan struct{})}
	l := liveOf(o)
	s.cur.Store(&l)
	return s, nil
}

// SetOnline starts (true) or stops (false) creating runners: only while a
// CI session is open can a new runner be told about jobs.
func (s *Scaler) SetOnline(on bool) {
	s.mu.Lock()
	s.online = on
	s.mu.Unlock()
}

// Target is the runner count the scaler aims for.
func (s *Scaler) Target() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.targetLocked()
}

func (s *Scaler) targetLocked() int {
	l := s.live()
	return min(l.MaxRunners, l.MinRunners+s.desired)
}

// HandleEvent implements ci.Handler: accept offers, mark busy runners,
// retire finished ones, then scale to the new demand.
func (s *Scaler) HandleEvent(ctx context.Context, ev ci.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(ev.Available) > 0 {
		refs := make([]string, len(ev.Available))
		for i, o := range ev.Available {
			refs[i] = o.Ref
		}
		if err := s.pool.Accept(ctx, refs); err != nil {
			return fmt.Errorf("accept jobs: %w", err)
		}
		jr, _ := s.jrec()
		jr.JobsAcquired(len(refs))
		s.book.add(s.o.Now(), ev.Available...)
	}
	s.book.add(s.o.Now(), ev.Assigned...) // GitHub assigns most jobs directly
	for _, j := range ev.Started {
		s.startedLocked(ctx, j)
	}
	for _, j := range ev.Completed {
		s.completedLocked(ctx, j)
	}
	if ev.Demand >= 0 {
		s.desired = ev.Demand
	}
	s.maintainLocked(ctx)
	return nil
}

// startedLocked marks a runner busy and attaches the job's volumes not
// attached on its claim yet (a contradicted claim kills the runner).
func (s *Scaler) startedLocked(ctx context.Context, j ci.RunnerJob) {
	s.book.started(j.Job)
	r := s.runners[j.Runner]
	if r == nil || r.busy {
		return
	}
	s.jobTimesLocked(r, j)
	s.notePrepLocked(ctx, r, j)
	r.busy, r.since = true, s.o.Now()
	r.job = jobInfo(j.Job, r.backend)
	s.o.Jobs.put(r.name, r.job)
	s.o.Recorder.JobStarted()
	s.log.Info("job started", "runner", r.name, "job", r.job.Job, "repo", r.job.Repo, "workflow", r.job.Workflow)
	if rest, ok := s.confirmEarlyLocked(ctx, r, j.Job); ok {
		s.startAttach(ctx, r, j.Job, rest, time.Time{})
	}
}

// completedLocked records a finished job and retires its runner.
func (s *Scaler) completedLocked(ctx context.Context, j ci.RunnerJob) {
	r := s.runners[j.Runner]
	if r == nil {
		s.resultLocked(j.Runner, j.Result) // already gone: its volumes may wait for it
		return
	}
	var d time.Duration
	if !r.since.IsZero() {
		d = s.o.Now().Sub(r.since)
	}
	r.job.Result = j.Result
	s.o.Jobs.put(r.name, r.job)
	s.jobCompleted(j, d)
	s.retireLocked(ctx, j.Runner, "job completed", ReasonJobCompleted)
}

// Tick checks which runners booted, retries failed removals, applies the
// timeouts and scales. Call it periodically (gha-scaleset: every 30 s).
func (s *Scaler) Tick(ctx context.Context) {
	s.checkBooted(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maintainLocked(ctx)
}

func (s *Scaler) maintainLocked(ctx context.Context) {
	for name, r := range s.runners {
		if r.pending {
			s.retireLocked(ctx, name, r.why, r.reason)
		}
	}
	s.enforceJobLocked(ctx)
	s.expireEarlyLocked(ctx)
	s.enforceStartLocked(ctx)
	s.enforceIdleLocked(ctx)
	s.reconcileLocked(ctx)
}

// enforceJobLocked removes busy runners whose job ran past JobTimeout.
func (s *Scaler) enforceJobLocked(ctx context.Context) {
	to := s.live().JobTimeout
	if to <= 0 {
		return
	}
	now := s.o.Now()
	for name, r := range s.runners {
		if r.busy && !r.pending && !r.since.IsZero() && now.Sub(r.since) > to {
			s.log.Warn("runner timed out", "runner", name, "timeout", "job")
			s.retireLocked(ctx, name, "job timeout", ReasonJobTimeout)
		}
	}
}

// enforceIdleLocked removes the oldest idle runners past IdleTimeout while
// more than MinRunners are idle.
func (s *Scaler) enforceIdleLocked(ctx context.Context) {
	l := s.live()
	if l.IdleTimeout <= 0 {
		return
	}
	idle := 0
	for _, r := range s.runners {
		if !r.busy && !r.pending {
			idle++
		}
	}
	now := s.o.Now()
	for name, r := range s.runners {
		if idle <= l.MinRunners {
			return
		}
		if !r.busy && !r.pending && now.Sub(r.started) > l.IdleTimeout {
			s.retireLocked(ctx, name, "idle", ReasonTimeout)
			idle--
		}
	}
}

// reconcileLocked starts runners until the target is reached. A refusal
// (no room now) or a failure stops this round; the next event or Tick
// tries again.
func (s *Scaler) reconcileLocked(ctx context.Context) {
	for s.online && len(s.runners) < s.targetLocked() {
		if s.heldLocked() {
			s.setQueueLocked(s.gated)
			return
		}
		if err := s.startLocked(ctx); err != nil {
			s.o.Recorder.RunnerStartFailed()
			level := slog.LevelError
			if errors.Is(err, hub.ErrAdmission) {
				level = slog.LevelInfo
				s.deferAdmission(err)
			}
			s.log.Log(ctx, level, "runner not started", "err", err)
			return
		}
		s.noteAdmitted()
	}
	if len(s.runners) >= s.targetLocked() {
		s.setQueueLocked("")
	}
	s.noteAdmitted()
	s.withdraw()
}

func (s *Scaler) withdraw() {
	if s.o.Withdraw != nil {
		s.o.Withdraw()
	}
}

func (s *Scaler) startLocked(ctx context.Context) error {
	name := s.o.NamePrefix + randHex()
	ph := Phases{DaemonMarks: DaemonMarks{Decided: s.o.Now(), WaitedFrom: s.wait.since}}
	reg, err := s.pool.Register(ctx, name)
	if err != nil {
		return fmt.Errorf("register %s: %w", name, err)
	}
	ph.Registered = s.o.Now()
	if err := s.prepareSlots(name); err != nil {
		s.revokeAfterFailure(ctx, name, reg.ID)
		return fmt.Errorf("prepare %s: %w", name, err)
	}
	if err := s.prepareDisk(name); err != nil {
		s.releaseSlots(name)
		s.revokeAfterFailure(ctx, name, reg.ID)
		return fmt.Errorf("prepare %s runner disk: %w", name, err)
	}
	if err := s.prepareVolumes(name); err != nil {
		s.releaseSlots(name)
		s.releaseDisk(name)
		s.revokeAfterFailure(ctx, name, reg.ID)
		return fmt.Errorf("prepare %s: %w", name, err)
	}
	env, tok := s.cacheEnvLocked(ctx, name, reg.Env)
	ph.Prepared = s.o.Now()
	h, res, err := s.sb.Create(ctx, s.o.Client, s.job(name, env))
	if err != nil {
		s.uncache(ctx, name, tok)
		s.releaseSlots(name)
		s.releaseDisk(name)
		s.releaseVolumes(name, s.o.Volumes)
		s.revokeAfterFailure(ctx, name, reg.ID)
		if !errors.Is(err, hub.ErrAdmission) {
			s.resetKept(ctx, "start failed")
		}
		return fmt.Errorf("create %s: %w", name, err)
	}
	ph.Started = s.o.Now()
	img := s.imageOf(ctx, res.Image)
	s.runners[name] = &runner{name: name, handle: h, backend: res.Backend, regID: reg.ID, cacheToken: tok, started: ph.Started,
		phases: ph, image: img}
	s.learnIDs(ctx)
	s.o.Recorder.RunnerStarted()
	s.log.Info("runner started", "runner", name, "sandbox", h, "register", ph.Registered.Sub(ph.Decided).Round(time.Millisecond),
		"prepare", ph.Prepared.Sub(ph.Registered).Round(time.Millisecond), "container", ph.Started.Sub(ph.Prepared).Round(time.Millisecond),
		"image", img.Ref, "imageVersion", img.Version)
	s.changed()
	return nil
}

func (s *Scaler) revokeAfterFailure(ctx context.Context, name, regID string) {
	if err := s.pool.Revoke(ctx, regID); err != nil {
		s.log.Warn("revoke after failed start", "runner", name, "err", err)
	}
}

// job is the SandboxJob for one runner: agent mode, the registration env
// (the JIT config) as the init's environment.
func (s *Scaler) job(name string, env map[string]string) hub.Job {
	return hub.Job{
		APIVersion: hub.APIVersion, Kind: hub.KindJob, Mode: hub.ModeAgent,
		Profile: s.o.Profile, Name: name,
		Agent: hub.Agent{Contract: s.o.Contract, Env: env},
	}
}

// retireLocked removes a runner's sandbox. A failed removal keeps the
// runner, marked pending, for the next Tick. Idempotent.
func (s *Scaler) retireLocked(ctx context.Context, name, why, reason string) {
	r := s.runners[name]
	if r == nil {
		return
	}
	if !r.pending {
		r.why, r.reason = why, reason
	}
	s.beforeRemoveLocked(r)
	err := s.delete(ctx, r.handle)
	if err != nil && !errors.Is(err, sandbox.ErrNotFound) {
		r.pending = true
		s.o.Recorder.RunnerRemoveFailed()
		s.log.Warn("runner removal failed", "runner", name, "why", r.why, "err", err)
		return
	}
	s.goneLocked(ctx, r)
	if r.why == "start timeout" || r.why == "job timeout" {
		s.resetKept(ctx, r.why) // the kept state may be what broke it
	}
}

// delete removes a sandbox within RemoveTimeout. It runs under s.mu: a
// sticky runner's commit holds events and ticks meanwhile; with sticky's
// maxRunners: 1 there is nothing else to run.
func (s *Scaler) delete(ctx context.Context, h hub.Handle) error {
	to := s.live().RemoveTimeout
	if to <= 0 {
		return s.sb.Delete(ctx, s.o.Client, h)
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), to)
	defer cancel()
	return s.sb.Delete(rctx, s.o.Client, h)
}

// resetKept drops the kept runner state, so the next runner starts fresh.
func (s *Scaler) resetKept(ctx context.Context, why string) {
	if s.o.ResetKept == nil {
		return
	}
	if err := s.o.ResetKept(context.WithoutCancel(ctx)); err != nil {
		s.log.Warn("sticky state reset failed", "reason", why, "err", err)
		return
	}
	s.log.Warn("sticky state reset: the next runner starts fresh", "reason", why)
}

// goneLocked forgets a removed runner and revokes its registration if it
// never ran a job (GitHub would otherwise keep an offline runner).
func (s *Scaler) goneLocked(ctx context.Context, r *runner) {
	s.beforeRemoveLocked(r)
	delete(s.runners, r.name)
	s.o.Jobs.drop(r.name)
	s.o.Recorder.RunnerRemoved(r.reason)
	s.log.Info("runner removed", "runner", r.name, "why", r.why)
	s.uncache(ctx, r.name, r.cacheToken)
	s.releaseSlots(r.name)
	s.releaseDisk(r.name)
	s.releaseGoneVolumesLocked(r)
	s.changed()
	if r.busy || r.regID == "" {
		return
	}
	if err := s.pool.Revoke(ctx, r.regID); err != nil {
		s.log.Warn("revoke failed", "runner", r.name, "err", err)
	}
}

func randHex() string {
	b := make([]byte, nameHexLen/2)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (Go 1.24+)
	return hex.EncodeToString(b)
}
