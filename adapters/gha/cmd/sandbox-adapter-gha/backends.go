package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	_ "github.com/bigbadbyte/runbox/adapters/ci/driver/runbox"  // driver "runbox" (RFC 005)
	_ "github.com/bigbadbyte/runbox/adapters/gha/driver/github" // driver "github"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/hub"
)

// backends are every built-in runtime's backend, by runner.runtime.
type backends map[string]app.Backend

// used are the runtimes the profiles run on, each once, in profile order.
func used(res *config.Resolved) []string {
	var out []string
	for _, p := range res.Profiles {
		if !containsStr(out, p.Run.Runtime) {
			out = append(out, p.Run.Runtime)
		}
	}
	return out
}

// newBackends opens the engine, builds every runtime's backend and
// resolves the profiles' runtimes against a boot probe (RFC 011): the
// runtimes a profile names, and runner.runtime auto's candidates up to its
// pick, are checked once (preflight, runner image contract and runtime
// label); the others only adopt their running leftovers.
func newBackends(ctx context.Context, res *config.Resolved, d deps) (backends, engine.Engine, error) {
	out, e, err := buildBackends(res, d)
	if err != nil {
		return nil, nil, err
	}
	err = res.ApplyRuntimes(out.prober(ctx, e, res.Profiles[0].Config))
	logProbe(d.log, res.Probe)
	if err != nil {
		return nil, nil, err
	}
	if switchGuard {
		if err := app.CheckSwitched(ctx, e); err != nil {
			return nil, nil, err
		}
	}
	return out, e, nil
}

// prober checks that this host runs runtime name: its backend's preflight
// and the runner image's contract and runtime label.
func (bs backends) prober(ctx context.Context, e engine.Engine, cfg *config.Config) config.Prober {
	return func(name string) error {
		b, ok := bs[name]
		if !ok {
			return fmt.Errorf("runtime %q is not built in", name)
		}
		if err := b.Preflight(ctx); err != nil {
			return fmt.Errorf("preflight: %w", err)
		}
		return checkImage(ctx, e, cfg, name)
	}
}

// checkRuntimes is -check-runtimes: the full probe report, then what each
// profile's runner.runtime resolves to (or why it can't).
func checkRuntimes(ctx context.Context, res *config.Resolved, d deps) error {
	bs, e, err := buildBackends(res, d)
	if err != nil {
		return err
	}
	probe := res.ProbeAll(bs.prober(ctx, e, res.Profiles[0].Config))
	fmt.Fprint(d.stdout, "runtime probe (runner.runtimePrecedence first):\n"+probe.Report())
	if err := res.ApplyRuntimes(probe.Prober()); err != nil {
		return err
	}
	fmt.Fprintln(d.stdout, "profiles:")
	for _, p := range res.Profiles {
		fmt.Fprintf(d.stdout, "  %s: %s\n", p.ID, p.Run.Runtime)
	}
	return nil
}

// logProbe logs the boot runtime probe, one line per runtime.
func logProbe(log *slog.Logger, probe config.RuntimeProbe) {
	for _, s := range probe {
		if s.Err == nil {
			log.Info("runtime probe", "runtime", s.Name, "available", true)
		} else {
			log.Info("runtime probe", "runtime", s.Name, "available", false, "why", s.Err.Error())
		}
	}
}

// buildBackends opens the engine and builds every runtime's backend.
func buildBackends(res *config.Resolved, d deps) (backends, engine.Engine, error) {
	ho, err := hostOptions(res, d)
	if err != nil {
		return nil, nil, err
	}
	e, err := d.newEngine()
	if err != nil {
		return nil, nil, fmt.Errorf("engine: %w", err)
	}
	cfg := res.Profiles[0].Config // runner.image and runner.imageAuth are root keys
	a := cfg.Run.ImageAuth        // the adapter pulls runner.image with it; runners never see it
	o := engine.Options{Engine: e, Image: cfg.Run.Image, Prefix: d.prefix, StateDir: stateDir(d.env, d.mkdir),
		ImageAuth: engine.ImageAuth{Username: a.Username, Password: a.Password}, KeepPrefix: app.KeepPrefix,
		PrivilegeGain: true} // jobs use sudo, as under gha-scaleset; the runtime's confinement still holds
	bo := app.BackendOptions{Engine: o, Host: ho}
	out := backends{}
	for _, r := range app.Runtimes {
		b, err := r.New(bo)
		if err != nil {
			return nil, nil, err
		}
		out[r.Name] = b
	}
	return out, e, nil
}

// checkImage is the runner image's contract (c's driver's) and runtime
// rt check (engines that can inspect images).
func checkImage(ctx context.Context, e engine.Engine, c *config.Config, rt string) error {
	ii, ok := e.(app.ImageInspector)
	if !ok {
		return nil
	}
	contract, err := driverContract(c.Driver)
	if err != nil {
		return err
	}
	return app.CheckImage(ctx, ii, c.Run.Image, rt, contract)
}

// driverContract is driver name's runner-image contract.
func driverContract(name string) (string, error) {
	drv, err := ci.Get(name)
	if err != nil {
		return "", err
	}
	return drv.Image().Contract, nil
}

// ordered are bs as registry backends: the used runtimes first (in
// profile order), then the rest in Runtimes order.
func (bs backends) ordered(res *config.Resolved) []sandbox.Backend {
	names := used(res)
	for _, r := range app.Runtimes {
		if !containsStr(names, r.Name) {
			names = append(names, r.Name)
		}
	}
	out := make([]sandbox.Backend, len(names))
	for i, n := range names {
		out[i] = bs[n]
	}
	return out
}

// hubOpts are what the hub takes besides the config.
type hubOpts struct {
	adm      *app.Admission // nil = the hub's default admission
	profiles []app.ProfileHost
	backends backends // newBackends': runtimes resolved
	eng      engine.Engine
}

// built is the hub with what it was built from.
type built struct {
	hub      *hub.Hub
	backends backends
	reg      *sandbox.Registry
	eng      engine.Engine
}

// newHub starts the hub over the backends newBackends built (adopting
// runners a previous process left running).
func newHub(ctx context.Context, res *config.Resolved, ho hubOpts, d deps) (built, error) {
	bs := ho.backends
	for _, p := range ho.profiles {
		app.WarnEscapable(d.log.With("profile", p.ID), p.Runtime)
	}
	reg, err := sandbox.NewRegistry(bs.ordered(res)...)
	var h *hub.Hub
	if err == nil {
		hc := app.HubConfig(reg, ho.profiles)
		if ho.adm != nil {
			hc.Admission = ho.adm
		}
		h, err = hub.New(hc)
	}
	if err != nil {
		return built{}, err
	}
	rep := h.Start(ctx)
	d.log.Info("hub started", "adopted", len(rep.Adopted), "reaped", len(rep.Reaped), "errors", len(rep.Errors))
	return built{h, bs, reg, ho.eng}, errors.Join(rep.Errors...)
}
