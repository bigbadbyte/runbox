package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/driver/github"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/rundisk"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
	"github.com/bigbadbyte/runbox/hub"
)

// Profiles (gha-scaleset rfc GHA-016): the root profile and every aux.<name>
// run in this process, each its own scale set, scaler and metrics series,
// over one hub, one admission (the host's room and root maxRunners) and one
// set of host services.

// selectProfiles keeps the profiles -profile names (comma-separated;
// "default" is the root profile); "" keeps all.
func selectProfiles(res *config.Resolved, only string) error {
	if only == "" {
		return nil
	}
	want := map[string]bool{}
	for _, n := range strings.Split(only, ",") {
		want[strings.TrimSpace(n)] = true
	}
	var keep []config.Profile
	for _, p := range res.Profiles {
		if want[p.ID] {
			keep = append(keep, p)
			delete(want, p.ID)
		}
	}
	if len(want) > 0 {
		miss := make([]string, 0, len(want))
		for n := range want {
			miss = append(miss, n)
		}
		return fmt.Errorf("-profile: unknown or inactive profile(s) %s (active: %s)", strings.Join(miss, ","), strings.Join(res.Names(), ","))
	}
	res.Profiles = keep
	return nil
}

// profileHosts are every profile with its runtime and runner host facts.
func profileHosts(res *config.Resolved, svc *app.Services, d deps) ([]app.ProfileHost, error) {
	out := make([]app.ProfileHost, 0, len(res.Profiles))
	for _, p := range res.Profiles {
		rt, err := app.RuntimeFor(p.Config)
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.ID, err)
		}
		rh, err := runnerHost(res, p, svc.RunnerDNS(p.ID), d)
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.ID, err)
		}
		out = append(out, app.ProfileHost{Profile: p, Runtime: rt, Host: rh})
	}
	return out, nil
}

// runnerHost resolves the host facts profile p's runner specs need:
// resolvers, the start volumes (staged by the root phase), the runner
// disks' root, and the disk IO limits apply to (only with a limit set, as
// gha-scaleset: the disk images' when capped, else Docker's root).
func runnerHost(res *config.Resolved, p config.Profile, dns []string, d deps) (app.RunnerHost, error) {
	cfg := p.Config
	rh := app.RunnerHost{DNS: dns, Slice: app.RunnerSlice(res, p.ID), JobVolumes: jobvol.FromConfig(cfg), StageDir: d.stages()}
	clones, err := clonemgr.Volumes(p.ID, cfg)
	if err != nil {
		return rh, err
	}
	rh.Clones = clones
	ioAt := app.IOLimitsAt
	if disk := rundisk.FromConfig(cfg, stateDir(d.env, d.mkdir)); disk.On() {
		rh.DiskRoot, ioAt = disk.Root, filepath.Dir(disk.Root)
	}
	if err := app.CheckVolumeDirs(p, d.log); err != nil {
		return rh, err
	}
	var st stage.Stager = stage.Checker{Dir: d.stages()}
	if d.checker != nil {
		st = d.checker(d.stages())
	}
	vols, err := app.StartMounts(p, st)
	if err != nil {
		return rh, err
	}
	rh.Volumes = vols
	if !app.IOLimited(cfg.Run.Resources.Max) {
		return rh, nil
	}
	find := d.ioDevice
	if find == nil {
		find = app.IODevice
	}
	dev, err := find(ioAt)
	if err != nil {
		return rh, fmt.Errorf("runner I/O limits: %w", err)
	}
	rh.IODev = dev
	return rh, nil
}

// openPools opens every profile's CI pool and checks its cloned volumes'
// ref rules against it.
func openPools(ctx context.Context, res *config.Resolved, d deps) ([]ci.Pool, error) {
	out := make([]ci.Pool, 0, len(res.Profiles))
	for _, p := range res.Profiles {
		pool, err := openPool(ctx, p, d)
		if err == nil {
			err = clonemgr.CheckRefRules(ctx, p.Config, pool, d.log)
		}
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.ID, err)
		}
		out = append(out, pool)
	}
	return out, nil
}

func openPool(ctx context.Context, p config.Profile, d deps) (ci.Pool, error) {
	spec := p.PoolSpec(p.ID, version)
	if d.openPool != nil {
		return d.openPool(ctx, spec)
	}
	drv, err := ci.Get(github.Name)
	if err != nil {
		return nil, err
	}
	return drv.Open(ctx, spec)
}

// shared is what every profile's scaler shares.
type shared struct {
	adm      *app.Admission
	svc      *app.Services
	hub      *hub.Hub
	backends backends
	reg      *metrics.Registry
	clones   clonemgr.Doer // nil: no profile has cloned volumes
	killBusy bool
}

// profileRun is one profile's running scale set.
type profileRun struct {
	id   string
	pool ci.Pool
	sc   *scaler.Scaler
	rec  *metrics.Recorder
	log  *slog.Logger
}

// newScalers builds every profile's scaler over its pool.
func newScalers(ctx context.Context, res *config.Resolved, pools []ci.Pool, sh shared, d deps) ([]profileRun, error) {
	out := make([]profileRun, 0, len(res.Profiles))
	for i, p := range res.Profiles {
		pr, err := newScaler(ctx, p, pools[i], sh, d)
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.ID, err)
		}
		out = append(out, pr)
	}
	return out, nil
}

func newScaler(ctx context.Context, p config.Profile, pool ci.Pool, sh shared, d deps) (profileRun, error) {
	log := d.log.With("profile", p.ID)
	n := app.NamesOf(p.ID)
	rec := sh.reg.Profile(metrics.ID{Profile: p.MetricsName(), ScaleSet: p.Name, Driver: github.Name})
	o := app.ScalerOptions(p.ID, p.Config, github.Contract, stateDir(d.env, d.mkdir), log)
	o.Recorder = rec
	o.Fits = sh.adm.Fits(n.Profile, p.Config)
	o.Withdraw = func() { sh.adm.Withdraw(n.Profile) }
	o.ResetKept = app.ResetKept(p.ID, p.Config, sh.backends[p.Run.Runtime])
	o.KillBusyOnExit = sh.killBusy
	sh.svc.Apply(p.ID, &o)
	if err := runnerStorage(p, pool, &o, sh.clones, d); err != nil {
		return profileRun{}, err
	}
	sc, err := scaler.New(o, pool, sh.hub)
	if err != nil {
		return profileRun{}, err
	}
	return profileRun{id: p.ID, pool: pool, sc: sc, rec: rec, log: log}, nil
}

// runnerStorage sets profile p's per-job volumes, runner disks and cloned
// volumes.
func runnerStorage(p config.Profile, pool ci.Pool, o *scaler.Options, clones clonemgr.Doer, d deps) error {
	var err error
	if o.JobVolumes, err = jobVolumes(p.Config, d); err != nil {
		return err
	}
	if o.Disk, err = runnerDisk(p.Config, stateDir(d.env, d.mkdir), d); err != nil {
		return err
	}
	o.Volumes, err = runnerVolumes(p, pool, clones, d)
	return err
}

// cacheTokens are every profile's runners' registry cache tokens.
func cacheTokens(runs []profileRun) func() []string {
	return func() []string {
		var out []string
		for _, r := range runs {
			out = append(out, r.sc.CacheTokens()...)
		}
		return out
	}
}

// runAll runs every profile's scale set until ctx ends; a profile that
// stops with an error doesn't stop the others (gha-scaleset supervisor).
func runAll(ctx context.Context, runs []profileRun, log *slog.Logger) error {
	var wg sync.WaitGroup
	errs := make([]error, len(runs))
	for i, r := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := app.Run(ctx, r.pool, r.sc, r.log, r.rec); err != nil {
				r.log.Error("profile stopped", "err", err)
				errs[i] = fmt.Errorf("profile %s: %w", r.id, err)
			}
		}()
	}
	wg.Wait()
	log.Info("all profiles stopped")
	return errors.Join(errs...)
}

// stickyReset drops the kept runner state (runner.sticky) of every
// selected profile and exits, as gha-scaleset's -sticky-reset. A runner
// that is up keeps its state until it is removed.
func stickyReset(ctx context.Context, res *config.Resolved, d deps) error {
	var bs backends
	var errs []error
	for _, p := range res.Profiles {
		if !p.Run.Sticky.Enabled {
			fmt.Fprintf(d.stdout, "profile %s: runner.sticky is off, nothing to reset\n", p.ID)
			continue
		}
		var err error
		if bs == nil {
			bs, err = newBackends(ctx, res, d)
		}
		if err == nil {
			err = app.ResetKept(p.ID, p.Config, bs[p.Run.Runtime])(ctx)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("profile %s: %w", p.ID, err))
			continue
		}
		fmt.Fprintf(d.stdout, "profile %s: sticky state %s dropped\n", p.ID, app.StickyKey(p.ID, p.Name))
	}
	return errors.Join(errs...)
}

// deleteScaleSets deletes every selected profile's scale set from GitHub
// and exits, as gha-scaleset's -delete-scaleset: no root phase, no
// runners, no metrics.
func deleteScaleSets(ctx context.Context, res *config.Resolved, d deps) error {
	var errs []error
	for _, p := range res.Profiles {
		pool, err := openPool(ctx, p, d)
		if err == nil {
			err = pool.Delete(ctx)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("profile %s: delete scale set %s: %w", p.ID, p.Name, err))
			continue
		}
		fmt.Fprintf(d.stdout, "profile %s: scale set %s deleted\n", p.ID, p.Name)
	}
	return errors.Join(errs...)
}
