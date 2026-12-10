// Package app wires the scale sets: a hub profile and client per profile
// for its runners, the shared admission, the scalers, and the CI session
// loops. cmd/sandbox-adapter-gha
// adds the real Docker engine, the runtime backends (app.Runtimes) and GitHub.
package app

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/hostsvc"
	"github.com/bigbadbyte/runbox/adapters/ci/jobvol"
	"github.com/bigbadbyte/runbox/adapters/ci/rundisk"
	"github.com/bigbadbyte/runbox/adapters/ci/scaler"
	"github.com/bigbadbyte/runbox/hub"
)

// Client, Profile and Owner name the root profile on the hub (NamesOf).
// The owner is what the engine labels runner containers with
// (sandbox-gha.gha.<runner>).
const (
	Client  = "gha"
	Profile = "gha"
	Owner   = "gha"
)

// RunnerInit is the runner image's own entrypoint (tini, then
// gha-entrypoint). Engine backends would otherwise run a keepalive.
var RunnerInit = []string{"/usr/bin/tini", "--", "/usr/local/bin/gha-entrypoint"}

// RunnerHost are host facts the runners' specs need.
type RunnerHost struct {
	DNS   []string // runner resolvers; nil = the engine's default (see config.RunnerDNS)
	IODev string   // disk for runner.resources.max.io* ("major:minor", IODevice)
	Slice string   // cgroup parent for limits.* (RunnerSlice); "" = Docker's default
	// Volumes: volumes.shared and the extra volumes (StartMounts).
	Volumes StartVolumes
	// JobVolumes: volumes.repo and volumes.workflow (jobvol.FromConfig):
	// each runner gets its receiving slots and their env.
	JobVolumes []jobvol.Volume
	// DiskRoot: where the runners' capped disks are mounted
	// (rundisk.Images.Root); each runner binds its own. "" = no disk cap.
	DiskRoot string
	// Init: the runner's init argv (the driver's ci.ImageContract.Init);
	// nil = RunnerInit.
	Init []string
	// Clones: the cloned volumes (clonemgr.Volumes); each runner binds its
	// clone, or its staging mount under StageDir.
	Clones   []clonemgr.Volume
	StageDir string
}

// ProfileHost is one gha profile with its runtime and runner host facts.
type ProfileHost struct {
	config.Profile
	Runtime Runtime
	Host    RunnerHost
}

// HubConfig is the hub over reg with one agent-mode hub profile, client and
// owner per gha profile (NamesOf). The hub enforces lifetime.max
// (runner.timeouts.lifetime); the scaler does the idle timeout, which needs
// CI state (a busy runner is never idle).
func HubConfig(reg *sandbox.Registry, ps []ProfileHost) hub.Config {
	hc := hub.Config{Registry: reg, Profiles: map[string]hub.Profile{}, Clients: map[string]hub.Client{}}
	for _, p := range ps {
		n := NamesOf(p.ID)
		hc.Profiles[n.Profile] = HubProfile(p, reg)
		hc.Clients[n.Client] = hub.Client{Owner: n.Owner, Profiles: []string{n.Profile}, MaxSandboxes: p.MaxRunners}
		hc.StopGrace = max(hc.StopGrace, p.Run.Timeouts.Stop.Duration)
	}
	return hc
}

// HubProfile is p's hub profile.
func HubProfile(p ProfileHost, reg *sandbox.Registry) hub.Profile {
	c, rt, rh := p.Config, p.Runtime, p.Host
	r := c.Run
	return hub.Profile{
		Backends:  []string{rt.Backend},
		Adopts:    adopts(reg, rt),
		Mode:      hub.ModeAgent,
		Image:     r.Image,
		Network:   sandbox.Network(r.Network),
		DNS:       rh.DNS,
		Mounts:    rh.Volumes.Mounts,
		Resources: hub.Resources{CPUs: r.Resources.Max.CPUs, MemoryMB: r.Resources.Max.MemoryMB, Pids: r.Resources.Max.Pids},
		Max:       r.Timeouts.Lifetime.Duration,
		StopGrace: r.Timeouts.Stop.Duration,
		Prepare: prepare(runnerSetup{dns: rh.DNS, env: slices.Concat(c.MirrorEnv(), rh.Volumes.Env, rt.Env),
			limits: runnerLimits(r.Resources, rh), fs: c.SandboxFS(), jobVols: rh.JobVolumes, diskRoot: rh.DiskRoot,
			clones: rh.Clones, stageDir: rh.StageDir, keep: Keep(p.ID, c, rh.DiskRoot), init: initOf(rh.Init)}),
	}
}

// adopts are the other runtimes' backends in reg: runners a previous
// process started there before runner.runtime changed keep running and
// are adopted (gha-scaleset adopts across its Docker runtimes).
func adopts(reg *sandbox.Registry, rt Runtime) []string {
	if reg == nil {
		return nil
	}
	var out []string
	for _, o := range Runtimes {
		if _, ok := reg.Get(o.Backend); ok && o.Backend != rt.Backend {
			out = append(out, o.Backend)
		}
	}
	return out
}

// runnerSetup is what every runner spec gets besides the hub's profile.
type runnerSetup struct {
	dns    []string       // resolvers for the nested dockerd (GHA_RUNNER_DNS)
	env    []string       // fixed env, e.g. DOCKERD_REGISTRY_MIRROR
	limits sandbox.Limits // floors, IO limits, cgroup parent (runnerLimits)
	fs     sandbox.FS     // runner.sandbox: tmpfs /tmp, shm, read-only paths
	// jobVols: per-job volume slots, per runner name
	jobVols []jobvol.Volume
	// diskRoot: the runner's capped disk directories, per runner name
	diskRoot string
	// clones: cloned volume binds, per runner name (cloneMounts)
	clones   []clonemgr.Volume
	stageDir string
	keep     sandbox.Keep // runner.sticky (Keep)
	init     []string     // the runner's init argv
}

func initOf(init []string) []string {
	if init == nil {
		return RunnerInit
	}
	return init
}

// prepare starts the image's entrypoint, adds the fixed env and the
// resolvers (in gha-scaleset's order) and the floors, and keeps the
// runner's registry cache token as a label, so a restarted adapter
// re-registers it.
func prepare(rs runnerSetup) func(context.Context, hub.Resolved, *sandbox.Spec) error {
	return func(_ context.Context, res hub.Resolved, s *sandbox.Spec) error {
		s.Init = append([]string(nil), rs.init...)
		s.Mounts = append(s.Mounts, rundisk.Mounts(rs.diskRoot, res.Name)...)
		s.Mounts = append(s.Mounts, cloneMounts(rs.clones, rs.stageDir, res.Name)...)
		ms, env := jobvol.RunnerSpec(rs.jobVols, res.Name)
		s.Mounts = append(s.Mounts, ms...)
		s.Env = append(s.Env, env...)
		s.Limits = withLimits(s.Limits, rs.limits)
		s.FS = rs.fs
		s.Keep = rs.keep
		s.Env = append(s.Env, rs.env...)
		if len(rs.dns) > 0 {
			s.Env = append(s.Env, "GHA_RUNNER_DNS="+strings.Join(rs.dns, ","))
		}
		for _, kv := range s.Env {
			if tok, ok := strings.CutPrefix(kv, hostsvc.EnvCacheToken+"="); ok && tok != "" {
				s.Labels = map[string]string{scaler.LabelCacheToken: tok}
			}
		}
		return nil
	}
}

// CacheOptions give each runner a registry cache token and the env to use
// it at url (empty = no cache).
func CacheOptions(c *config.Config, url string, client scaler.RegistryCache) scaler.Cache {
	if url == "" || client == nil || !c.UsesCache() {
		return scaler.Cache{}
	}
	regs := c.Registries()
	return scaler.Cache{
		Client:   client,
		Env:      func(tok string) map[string]string { return hostsvc.CacheEnv(url, tok, regs) },
		NewToken: hostsvc.NewToken,
	}
}

// ScalerOptions are profile id's scaler options from its config c; the job
// store lives in stateDir ("" = memory only, as gha-scaleset).
func ScalerOptions(id string, c *config.Config, contract, stateDir string, log *slog.Logger) scaler.Options {
	t := c.Run.Timeouts
	n := NamesOf(id)
	return scaler.Options{
		Client: n.Client, Profile: n.Profile, NamePrefix: c.Run.NamePrefix, Contract: contract,
		MinRunners: c.MinRunners, MaxRunners: c.MaxRunners, IdleTimeout: t.Idle.Duration, JobTimeout: t.Job.Duration, Logger: log,
		StartTimeout: t.Start.Duration, AdmissionTimeout: t.Admission.Duration,
		Jobs:          scaler.OpenJobStore(stateDir, StoreProfile(id), c.Name),
		RemoveTimeout: RemoveTimeout(c),
	}
}

// StickyRemoveTimeout: a sticky runner's removal first commits its root
// filesystem, so an attempt gets at least this long (gha-scaleset's).
const StickyRemoveTimeout = 10 * time.Minute

// RemoveTimeout bounds one removal attempt: the hub's graceful stop
// (runner.timeouts.stop), then gha-scaleset's per-attempt budget, also
// runner.timeouts.stop, at least StickyRemoveTimeout for sticky runners.
func RemoveTimeout(c *config.Config) time.Duration {
	stop := c.Run.Timeouts.Stop.Duration
	if c.Run.Sticky.Enabled {
		return stop + max(stop, StickyRemoveTimeout)
	}
	return 2 * stop
}

// Session is the CI side the loop drives (ci.Pool's Run).
type Session interface {
	Run(ctx context.Context, h ci.Handler) error
}

// Timing of the loops; variables so tests can shorten them.
var (
	TickEvery    = 30 * time.Second
	FirstBackoff = 5 * time.Second
	MaxBackoff   = 5 * time.Minute
)

// Monitor exports the loop's state (package metrics implements it).
type Monitor interface {
	Observe(scaler.Stats)
	SetReady()
}

// Restarter is an optional Monitor part: a CI session that ended with an
// error and is reconnected (gha-scaleset profile_restarts_total).
type Restarter interface {
	Restarted()
}

type nopMonitor struct{}

func (nopMonitor) Observe(scaler.Stats) {}
func (nopMonitor) SetReady()            {}

// Run adopts leftover runners, then keeps a CI session open until ctx ends,
// reconnecting with backoff, and ticks the scaler. mon (nil = none) turns
// ready after adoption and sees the scaler's state on every tick and
// session change. On return idle runners are removed and busy ones left
// for the next process (unless the scaler's KillBusyOnExit).
func Run(ctx context.Context, sess Session, sc *scaler.Scaler, log *slog.Logger, mon Monitor) error {
	if mon == nil {
		mon = nopMonitor{}
	}
	if err := sc.Watch(ctx); err != nil {
		return err
	}
	n, err := sc.Adopt(ctx)
	if err != nil {
		return err
	}
	log.Info("adopted runners", "count", n)
	sc.CleanupStaleSlots()
	mon.SetReady()
	tctx, stopTick := context.WithCancel(ctx)
	ticked, claims := make(chan struct{}), make(chan struct{})
	go func() { defer close(claims); sc.WatchClaims(tctx) }()
	defer func() {
		stopTick()
		<-ticked
		<-claims
		sc.Shutdown(context.WithoutCancel(ctx), sc.KillBusyOnExit())
		sc.WaitAttach()
		mon.Observe(sc.Stats())
	}()
	every := TickEvery
	go func() { defer close(ticked); tick(tctx, sc, log, mon, every) }()
	backoff := FirstBackoff
	for {
		sc.SetOnline(true)
		mon.Observe(sc.Stats())
		err := sess.Run(ctx, sc)
		sc.SetOnline(false)
		mon.Observe(sc.Stats())
		if ctx.Err() != nil {
			return nil
		}
		if r, ok := mon.(Restarter); ok {
			r.Restarted()
		}
		log.Error("CI session ended, reconnecting", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, MaxBackoff)
	}
}

func tick(ctx context.Context, sc *scaler.Scaler, log *slog.Logger, mon Monitor, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := sc.Sync(ctx); err != nil {
			log.Warn("sync runners", "err", err)
		}
		sc.Tick(ctx)
		mon.Observe(sc.Stats())
	}
}
