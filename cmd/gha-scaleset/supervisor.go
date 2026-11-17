package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/bigbadbyte/lib-devops/libs/go/configuration"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
)

// supervisor runs the profiles and applies config reloads to them (rfc
// GHA-029 §3, §4): live keys go to the running scaler, profile keys
// restart that profile (runners kept and re-adopted), added profiles start,
// removed ones stop. Root-phase keys are left to the self-restart handler.
type supervisor struct {
	d     *daemon
	ctx   context.Context
	mu    sync.Mutex
	run   map[string]*profileRun // by profile id
	wg    sync.WaitGroup
	errMu sync.Mutex
	errs  []error
	start func(ctx context.Context, p config.Profile) (readyProfile, error) // preflight one profile
}

// profileRun is one running profile.
type profileRun struct {
	p      config.Profile
	cancel context.CancelFunc
	done   chan struct{}
	sc     *scaler.Scaler // set once running (nil while starting)
	scMu   sync.Mutex
}

func (pr *profileRun) setScaler(sc *scaler.Scaler) {
	pr.scMu.Lock()
	pr.sc = sc
	pr.scMu.Unlock()
}

func (pr *profileRun) scaler() *scaler.Scaler {
	pr.scMu.Lock()
	defer pr.scMu.Unlock()
	return pr.sc
}

func newSupervisor(ctx context.Context, d *daemon) *supervisor {
	return &supervisor{d: d, ctx: ctx, run: map[string]*profileRun{}, start: d.preflightOne}
}

// launch starts r (already preflighted) in its own goroutine.
func (s *supervisor) launch(r readyProfile) {
	ctx, cancel := context.WithCancel(s.ctx)
	pr := &profileRun{p: r.p, cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	s.run[r.p.ID] = pr
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(pr.done)
		pm := s.d.rec.Profile(metricsID(r.p))
		pm.Limits(r.p.MinRunners, r.p.MaxRunners)
		pm.Runtime(r.rt.Name(), confinement(r.rt.Capabilities()))
		err := s.d.runProfile(ctx, r.rt, r, pm, pr.setScaler)
		if err != nil && !errors.Is(err, context.Canceled) {
			s.errMu.Lock()
			s.errs = append(s.errs, fmt.Errorf("profile %s: %w", r.p.ID, err))
			s.errMu.Unlock()
		}
	}()
}

// wait blocks until every profile has stopped; the joined errors.
func (s *supervisor) wait() error {
	s.wg.Wait()
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return errors.Join(s.errs...)
}

// stop ends one profile (as on shutdown: busy runners keep running and are
// adopted by its next instance or the next process).
func (s *supervisor) stop(id string) {
	s.mu.Lock()
	pr := s.run[id]
	delete(s.run, id)
	s.mu.Unlock()
	if pr != nil {
		pr.cancel()
		<-pr.done
	}
}

// apply reconciles the running profiles with res after a reload. changed
// are the effective-tree keys that changed.
func (s *supervisor) apply(res *config.Resolved, changed []string) {
	want := map[string]config.Profile{}
	for _, p := range res.Profiles {
		want[p.ID] = p
	}
	restart := profilesNeeding(changed, config.ReloadProfile)
	s.mu.Lock()
	var stop []string
	for id := range s.run {
		if _, ok := want[id]; !ok || restart[id] {
			stop = append(stop, id)
		}
	}
	s.mu.Unlock()
	for _, id := range stop {
		s.d.log.Info("config reload: stopping profile", "profile", id, "reason", reasonOf(want, id))
		s.stop(id)
	}
	for _, p := range res.Profiles {
		s.mu.Lock()
		pr, running := s.run[p.ID]
		s.mu.Unlock()
		if running {
			s.updateLive(pr, p)
			continue
		}
		s.startProfile(p)
	}
}

func reasonOf(want map[string]config.Profile, id string) string {
	if _, ok := want[id]; !ok {
		return "removed"
	}
	return "changed (restart of this profile)"
}

// startProfile preflights and launches p; a failure is logged and the
// profile stays down until the next reload (the others keep running).
func (s *supervisor) startProfile(p config.Profile) {
	r, err := s.start(s.ctx, p)
	if err != nil {
		s.d.log.Error("config reload: profile not started (preflight failed); retried on the next change", "profile", p.ID, "err", err)
		return
	}
	s.d.log.Info("config reload: starting profile", "profile", p.ID)
	s.launch(r)
}

// updateLive hands a running profile's scaler the new live values.
func (s *supervisor) updateLive(pr *profileRun, p config.Profile) {
	pr.p = p
	sc := pr.scaler()
	if sc == nil {
		return // still starting: it was built from the latest config anyway
	}
	l, err := s.d.liveOf(p)
	if err != nil {
		s.d.log.Error("config reload: runner template", "profile", p.ID, "err", err)
		return
	}
	sc.Update(l)
	s.d.rec.Profile(metricsID(p)).Limits(p.MinRunners, p.MaxRunners)
}

// profilesNeeding: the profile ids with a changed key of class cls.
func profilesNeeding(changed []string, cls string) map[string]bool {
	out := map[string]bool{}
	for _, k := range changed {
		rest, ok := strings.CutPrefix(k, "profiles.")
		if !ok {
			continue
		}
		id, key, _ := strings.Cut(rest, ".")
		if config.ReloadClass(key) == cls {
			out[id] = true
		}
	}
	return out
}

// subscribe wires the supervisor and the daemon-wide live handlers to the
// effective tree.
func (s *supervisor) subscribe(rl *reloader) {
	rl.effective.OnChange([]string{"profiles"}, func(c configuration.Change) {
		s.apply(rl.current(), c.Keys)
	})
	rl.effective.OnChange([]string{"global.maxRunners"}, func(configuration.Change) {
		res := rl.current()
		s.d.budget.SetLimit(res.GlobalMax)
		s.d.rec.SetGlobalMax(res.GlobalMax)
	})
}

// preflightOne: one profile's preflight (a profile added or restarted by
// a config reload, rfc GHA-029).
func (d *daemon) preflightOne(ctx context.Context, p config.Profile) (readyProfile, error) {
	plog := d.log.With("profile", p.ID, "driver", p.Driver)
	rt, err := backendOf(p.Run.Runtime)
	if err != nil {
		return readyProfile{}, err
	}
	pool, err := prepare(ctx, rt, p, plog)
	if err != nil {
		return readyProfile{}, err
	}
	plog.Info("preflight ok", "url", p.URL, "pool", p.Config.Name, "runtime", p.Run.Runtime,
		"network", p.Run.Network, "image", p.Run.Image)
	return readyProfile{p, pool, plog, rt}, nil
}

// liveOf: a profile's reloadable scaler values (rfc GHA-029 §4, class
// live), built exactly as newScaler builds them at start.
func (d *daemon) liveOf(p config.Profile) (scaler.Live, error) {
	tmpl, err := d.runnerSpec(p, d.log)
	if err != nil {
		return scaler.Live{}, err
	}
	cfg := p.Config
	t := cfg.Run.Timeouts
	return scaler.Live{MinRunners: cfg.MinRunners, MaxRunners: cfg.MaxRunners, Template: tmpl,
		Timeouts: scaler.Timeouts{MaxLifetime: t.Lifetime.Duration, IdleTimeout: t.Idle.Duration, StartTimeout: t.Start.Duration,
			JobTimeout: t.Job.Duration, RemoveTimeout: t.Stop.Duration},
		Need: needOf(cfg.Run.Resources), Priority: cfg.Run.Priority, MaxWait: t.Admission.Duration,
		CacheRegistries: d.gw.registries(p)}, nil
}
