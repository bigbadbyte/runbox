package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/configuration"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/hub"
)

// supervisor runs the profiles and applies config reloads to them
// (gha-scaleset rfc GHA-029 §3, §4): live keys go to the running scaler and
// the hub profile, profile keys restart that profile (runners kept and
// re-adopted), added profiles start, removed ones stop. Root-phase keys are
// left to the restart handler (restartOnRootKeys).
type supervisor struct {
	ctx   context.Context
	sh    shared
	b     built
	d     deps
	mu    sync.Mutex
	run   map[string]*profileRun // by profile id
	wg    sync.WaitGroup
	apMu  sync.Mutex // one reconcile at a time
	errMu sync.Mutex
	errs  []error
}

// profileRun is one profile's running scale set.
type profileRun struct {
	p      config.Profile
	pool   ci.Pool
	sc     *scaler.Scaler
	rec    *metrics.Recorder
	log    *slog.Logger
	cancel context.CancelFunc
	done   chan struct{}
	// untrack drops the runners from the resource metrics (nil: none).
	untrack func()
}

// removePoll: how often a removed profile's runners are checked;
// usedEvery: how often the global budget's use and the host capacity are exported (variables so
// tests can shorten them).
var (
	removePoll = 30 * time.Second
	usedEvery  = 15 * time.Second
)

func newSupervisor(ctx context.Context, sh shared, b built, d deps) *supervisor {
	return &supervisor{ctx: ctx, sh: sh, b: b, d: d, run: map[string]*profileRun{}}
}

// launch runs pr until its profile stops or the daemon does.
func (s *supervisor) launch(pr *profileRun) {
	ctx, cancel := context.WithCancel(s.ctx)
	pr.cancel, pr.done = cancel, make(chan struct{})
	s.mu.Lock()
	s.run[pr.p.ID] = pr
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(pr.done)
		err := app.Run(ctx, pr.pool, pr.sc, pr.log, pr.rec)
		if err != nil && !errors.Is(err, context.Canceled) {
			pr.log.Error("profile stopped", "err", err)
			s.errMu.Lock()
			s.errs = append(s.errs, fmt.Errorf("profile %s: %w", pr.p.ID, err))
			s.errMu.Unlock()
		}
	}()
}

// wait blocks until every profile has stopped; the joined errors. A
// profile that stops with an error doesn't stop the others.
func (s *supervisor) wait() error {
	go s.exportUsed()
	s.wg.Wait()
	s.d.log.Info("all profiles stopped")
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return errors.Join(s.errs...)
}

// exportUsed keeps the global budget's use current in the metrics.
func (s *supervisor) exportUsed() {
	t := time.NewTicker(usedEvery)
	defer t.Stop()
	for {
		s.sh.reg.SetGlobalUsed(s.sh.adm.Budget.Used())
		s.sh.reg.SetHostCapacity(capacity(s.sh.adm.Ledger.Allocatable()), capacity(s.sh.adm.Ledger.Booked()))
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
	}
}

func capacity(c hub.Capacity) metrics.Capacity {
	return metrics.Capacity{CPUs: c.CPUs, MemoryMB: c.MemoryMB, DiskMB: c.DiskMB}
}

// cacheTokens are every running profile's runners' registry cache tokens.
func (s *supervisor) cacheTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for _, pr := range s.run {
		out = append(out, pr.sc.CacheTokens()...)
	}
	return out
}

func (s *supervisor) running(id string) (*profileRun, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pr, ok := s.run[id]
	return pr, ok
}

// stop ends one profile as on shutdown: busy runners keep running and are
// adopted by its next instance or the next process.
func (s *supervisor) stop(id string) *profileRun {
	s.mu.Lock()
	pr := s.run[id]
	delete(s.run, id)
	s.mu.Unlock()
	if pr != nil {
		pr.cancel()
		<-pr.done
		s.sh.reg.Forget(pr.rec)
		if pr.untrack != nil {
			pr.untrack()
		}
	}
	return pr
}

// apply reconciles the running profiles with res after a reload; changed
// are the effective-tree keys that changed.
func (s *supervisor) apply(res *config.Resolved, changed []string) {
	s.apMu.Lock()
	defer s.apMu.Unlock()
	// Held for the whole reconcile, so wait() never reads "every profile
	// restarted" as "all stopped". Not once shutting down.
	if s.ctx.Err() != nil {
		return
	}
	s.wg.Add(1)
	defer s.wg.Done()
	if err := s.sh.svc.Reload(res); err != nil {
		s.d.log.Error("config reload: host services; profiles keep their current settings", "err", err)
		return
	}
	want := profileIDs(res)
	for _, id := range s.toStop(want, profilesNeeding(changed, config.ReloadProfile)) {
		s.d.log.Info("config reload: stopping profile", "profile", id, "reason", reasonOf(want, id))
		if pr := s.stop(id); pr != nil && !want[id] {
			go s.retireRemoved(pr)
		}
	}
	for _, p := range res.Profiles {
		if pr, ok := s.running(p.ID); ok {
			s.updateLive(res, pr, p)
			continue
		}
		if err := s.startProfile(res, p); err != nil {
			s.d.log.Error("config reload: profile not started; retried on the next change", "profile", p.ID, "err", err)
		}
	}
}

// toStop: the running profiles removed (not in want) or to restart.
func (s *supervisor) toStop(want, restart map[string]bool) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for id := range s.run {
		if !want[id] || restart[id] {
			out = append(out, id)
		}
	}
	return out
}

func reasonOf(want map[string]bool, id string) string {
	if !want[id] {
		return "removed"
	}
	return "changed (restart of this profile)"
}

// retireRemoved: once a removed profile's last runner is gone, its scale
// set is deleted from GitHub and its hub client and profile dropped. It
// gives up when the daemon stops (logged: -delete-scaleset) or the profile
// comes back.
func (s *supervisor) retireRemoved(pr *profileRun) {
	n := app.NamesOf(pr.p.ID)
	log := s.d.log.With("profile", pr.p.ID)
	for {
		if _, back := s.running(pr.p.ID); back {
			return
		}
		infos, err := s.b.hub.List(s.ctx, n.Client)
		if err == nil && len(infos) == 0 {
			if err := pr.pool.Delete(context.WithoutCancel(s.ctx)); err != nil {
				log.Error("config reload: delete the removed profile's scale set", "err", err)
			} else {
				log.Info("config reload: removed profile's scale set deleted")
			}
			s.dropClient(pr.p.ID)
			return
		}
		select {
		case <-s.ctx.Done():
			log.Warn("removed profile's scale set not deleted (runners still busy at shutdown); delete it with -delete-scaleset")
			return
		case <-time.After(removePoll):
		}
	}
}

// dropClient removes a retired profile's hub client and profile (unless it
// came back meanwhile).
func (s *supervisor) dropClient(id string) {
	s.apMu.Lock()
	defer s.apMu.Unlock()
	if _, back := s.running(id); back {
		return
	}
	n := app.NamesOf(id)
	if err := s.b.hub.RemoveClient(n.Client); err == nil {
		_ = s.b.hub.RemoveProfile(n.Profile)
		s.sh.adm.Withdraw(n.Profile)
	}
}

// updateLive applies a running profile's live keys: a new runner image is
// pulled and checked first (runner starts never pull with credentials),
// then the hub profile (the runner template) and the scaler's values.
func (s *supervisor) updateLive(res *config.Resolved, pr *profileRun, p config.Profile) {
	old := pr.p
	log := s.d.log.With("profile", p.ID)
	if err := s.preflightImage(old, p); err != nil {
		log.Error("config reload: new runner image not usable; this profile keeps its previous runner settings", "image", p.Run.Image, "err", err)
		return
	}
	n := app.NamesOf(p.ID)
	if err := s.setHubProfile(res, p); err != nil {
		log.Error("config reload: runner template; this profile keeps its previous runner settings", "err", err)
		return
	}
	t := p.Run.Timeouts
	l := scaler.Live{MinRunners: p.MinRunners, MaxRunners: p.MaxRunners, IdleTimeout: t.Idle.Duration, JobTimeout: t.Job.Duration,
		StartTimeout: t.Start.Duration, RemoveTimeout: app.RemoveTimeout(p.Config), AdmissionTimeout: t.Admission.Duration,
		Fits: s.sh.adm.Fits(n.Profile, p.Config)}
	if err := pr.sc.Update(l); err != nil {
		log.Error("config reload: scaler values", "err", err)
		return
	}
	pr.p = p
}

// setHubProfile sets p's demand and hub profile (its runner template).
func (s *supervisor) setHubProfile(res *config.Resolved, p config.Profile) error {
	n := app.NamesOf(p.ID)
	if err := s.sh.adm.Set(n.Profile, p.Config); err != nil {
		return err
	}
	ph, err := profileHost(res, p, s.sh.svc, s.d)
	if err != nil {
		return err
	}
	return s.b.hub.SetProfile(n.Profile, app.HubProfile(ph, s.b.reg))
}

// preflightImage: a changed runner.image (or its credentials) is pulled and
// contract-checked before new runners use it.
func (s *supervisor) preflightImage(old, p config.Profile) error {
	if old.Run.Image == p.Run.Image && old.Run.ImageAuth == p.Run.ImageAuth {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Minute)
	defer cancel()
	if err := pullImage(ctx, s.b.eng, p.Run.Image, p.Run.ImageAuth); err != nil {
		return err
	}
	return checkImage(ctx, s.b.eng, p.Run.Image, p.Run.Runtime)
}

// pullImage pulls img, with the credentials when set.
func pullImage(ctx context.Context, e engine.Engine, img string, a config.ImageAuth) error {
	if a.Username == "" && a.Password == "" {
		return e.EnsureImage(ctx, img)
	}
	ap, ok := e.(engine.AuthPuller)
	if !ok {
		return errors.New("runner.imageAuth: the engine cannot pull with credentials")
	}
	return ap.EnsureImageAuth(ctx, img, engine.ImageAuth{Username: a.Username, Password: a.Password})
}

// startProfile starts an added or restarted profile: its backend's and
// image's checks, hub profile and client (adopting a new client's runners),
// CI pool and scaler.
func (s *supervisor) startProfile(res *config.Resolved, p config.Profile) error {
	b, ok := s.b.backends[p.Run.Runtime]
	if !ok {
		return fmt.Errorf("runner.runtime %q: unknown", p.Run.Runtime)
	}
	if err := b.Preflight(s.ctx); err != nil {
		return fmt.Errorf("runner.runtime %s: preflight: %w", p.Run.Runtime, err)
	}
	if err := checkImage(s.ctx, s.b.eng, p.Run.Image, p.Run.Runtime); err != nil {
		return err
	}
	if err := s.setHubProfile(res, p); err != nil {
		return err
	}
	if err := s.setClient(p); err != nil {
		return err
	}
	pool, err := openPool(s.ctx, p, s.d)
	if err == nil {
		err = clonemgr.CheckRefRules(s.ctx, p.Config, pool, s.d.log)
	}
	if err != nil {
		return err
	}
	pr, err := newScaler(s.ctx, p, pool, s.sh, s.d)
	if err != nil {
		return err
	}
	s.d.log.Info("config reload: starting profile", "profile", p.ID)
	s.launch(pr)
	return nil
}

// setClient sets p's hub client; a client the hub didn't have yet adopts
// the runners a previous process left for it.
func (s *supervisor) setClient(p config.Profile) error {
	n := app.NamesOf(p.ID)
	_, err := s.b.hub.List(s.ctx, n.Client)
	known := err == nil
	if err := s.b.hub.SetClient(n.Client, hub.Client{Owner: n.Owner, Profiles: []string{n.Profile}, MaxSandboxes: p.MaxRunners}); err != nil {
		return err
	}
	if known {
		return nil
	}
	rep := s.b.hub.AdoptClient(s.ctx, n.Client)
	s.d.log.Info("profile adopted", "profile", p.ID, "adopted", len(rep.Adopted), "reaped", len(rep.Reaped), "errors", len(rep.Errors))
	return errors.Join(rep.Errors...)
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

// subscribe wires the supervisor and the daemon-wide live values to the
// effective tree.
func (s *supervisor) subscribe(rl *reloader) {
	rl.effective.OnChange([]string{"profiles"}, func(c configuration.Change) {
		s.apply(rl.current(), c.Keys)
	})
	rl.effective.OnChange([]string{"global.maxRunners"}, func(configuration.Change) {
		res := rl.current()
		s.sh.adm.Budget.SetLimit(res.GlobalMax)
		s.sh.reg.SetGlobalMax(res.GlobalMax)
	})
}
