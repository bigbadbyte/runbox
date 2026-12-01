// Command sandbox-adapter-gha runs GitHub Actions runners as sandboxes
// (sysbox, or confined runc: runner.runtime) through the sandbox hub
// (RFC 061): one scale set per process.
//
//	sandbox-adapter-gha [-config file.yaml] [--<key> value ...] [-check]
//	sandbox-adapter-gha ... -setup-network [-check]   # as root: runner network + firewall, runner slices
//	sandbox-adapter-gha -version | -print-schema | ... -print-config
//
// The config is gha-scaleset's (keys, env GHA_SCALESET_*, flags); a feature
// the adapter has not ported yet is refused at load (PARITY.md).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/driver/github"
	"github.com/bigbadbyte/runbox/adapters/gha/hostnet"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup/dockernet"
	"github.com/bigbadbyte/runbox/adapters/gha/privdrop"
	"github.com/bigbadbyte/runbox/adapters/gha/rundisk"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/engine/docker"
	"github.com/bigbadbyte/runbox/hub"
)

// version is set at build time (-ldflags -X main.version=...).
var version = "dev"

func main() {
	if code, ok := sandboxHelper(os.Args); ok {
		os.Exit(code)
	}
	// A dropped child of a serving root parent locks itself down before
	// anything else runs (privdrop.LockDownChild; no-op otherwise).
	if err := privdrop.LockDownChild(); err != nil {
		fmt.Fprintln(os.Stderr, "lock down:", err)
		os.Exit(1)
	}
	os.Exit(realMain(os.Args[1:], dockerEngine))
}

func realMain(args []string, newEngine func() (engine.Engine, error)) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	d := deps{newEngine: newEngine, env: osEnv(), mkdir: os.MkdirAll, stdout: os.Stdout, newNets: dockerNets, iptables: netfw.IPTables, host: netsetup.RealHost,
		hostDNS: hostnet.HostDNS, controls: app.RealControls}
	err := run(ctx, args, os.Stderr, d)
	var code exitCode
	switch {
	case errors.As(err, &code):
		return int(code)
	case err != nil:
		log.Error("exit", "err", err)
		return 1
	}
	return 0
}

// deps are the outside world; tests replace them.
type deps struct {
	newEngine  func() (engine.Engine, error)
	env        envSource                                           // GHA_SCALESET_*, STATE_DIRECTORY
	mkdir      func(string, os.FileMode) error                     // the default state dir
	stdout     io.Writer                                           // -version, -print-config, -print-schema; also the log
	openPool   func(context.Context, ci.PoolSpec) (ci.Pool, error) // nil = the github driver
	prefix     string                                              // container name prefix; "" = the engine default
	newNets    func() (netsetup.Networks, error)                   // -setup-network
	iptables   netfw.Runner
	host       netsetup.Host
	log        *slog.Logger                      // until the config sets logLevel/logFormat; nil = from the config
	newLinks   func() (app.Nets, error)          // runner network and container IPs; nil = dockernet
	hostDNS    func() []netip.Addr               // the host's upstream DNS (forwarder fallback)
	ioDevice   func(string) (string, error)      // disk of a path, for IO limits; nil = app.IODevice
	systemctl  func(...string) error             // runner slices (-setup-network); nil = app.Systemctl
	controls   func(*config.Config) app.Controls // registry cache and DNS forwarder clients
	stageDir   string                            // volume staging mounts; "" = stage.Dir
	stager     func(dir string) stage.Stager     // root phase; nil = stage.Host
	checker    func(dir string) stage.Stager     // main process; nil = stage.Checker
	privs                                        // user: (drop.go)
	clonesDeps                                   // cloned volumes (clones.go)
}

func (d deps) stages() string {
	if d.stageDir != "" {
		return d.stageDir
	}
	return stage.Dir
}

func dockerEngine() (engine.Engine, error) { return docker.New() }

func dockerNets() (netsetup.Networks, error) { return dockernet.New() }

func (d deps) links() (app.Nets, error) {
	if d.newLinks != nil {
		return d.newLinks()
	}
	return dockernet.New()
}

// prepareRun loads the config and sets up the log; cfg nil = done (a
// one-shot flag was served).
func prepareRun(args []string, stderr io.Writer, d *deps) (*cliFlags, *config.Resolved, error) {
	fs, f := newFlagSet(stderr)
	if d.child() && config.Handed == nil {
		config.Handed = privdrop.TakeHandoff() // root-only files, read by the parent
	}
	res, err := loadConfig(fs, f, args, d.env)
	if err != nil {
		return nil, nil, fmt.Errorf("config: %w", err)
	}
	if oneShot(f, res, d.stdout) {
		return f, nil, nil
	}
	if d.log == nil {
		d.log = newLogger(d.stdout, res.LogLevel, res.LogFormat)
	}
	for _, n := range config.Deprecations() {
		d.log.Warn("deprecated config", "note", n)
	}
	return f, res, nil
}

func run(ctx context.Context, args []string, stderr io.Writer, d deps) error {
	f, res, err := prepareRun(args, stderr, &d)
	if err != nil || res == nil {
		return err
	}
	cfg := res.Profiles[0].Config
	if done, err := maintenance(ctx, res, f, stderr, d); done {
		return err
	}
	if done, err := setup(ctx, res, f, d); done || err != nil {
		return err
	}
	adm, err := app.NewAdmission(cfg)
	if err != nil {
		return err
	}
	svc, err := services(ctx, cfg, d)
	if err != nil {
		return err
	}
	rh, err := runnerHost(res, svc.RunnerDNS, d)
	if err != nil {
		return err
	}
	h, b, err := newHub(ctx, res, hubOpts{adm: adm, RunnerHost: rh}, d)
	if err != nil {
		return err
	}
	defer h.Close()
	pool, err := openPool(ctx, cfg, d)
	if err == nil {
		err = clonemgr.CheckRefRules(ctx, cfg, pool, d.log)
	}
	if err != nil {
		return err
	}
	if *f.check {
		fmt.Fprintln(stderr, "ok:", pool.Info().Name)
		return nil
	}
	rec := metrics.New(version, metrics.ID{Profile: metrics.RootProfile, ScaleSet: cfg.Name, Driver: github.Name})
	o := app.ScalerOptions(cfg, github.Contract, stateDir(d.env, d.mkdir), d.log)
	o.Recorder = rec
	o.Fits = app.Fits(cfg, adm)
	o.ResetKept = app.ResetKept(cfg, b)
	o.KillBusyOnExit = *f.killBusy
	svc.Apply(&o)
	if err := runnerStorage(ctx, cfg, pool, &o, d); err != nil {
		return err
	}
	svc.FirewallOK = rec.SetDNSFirewallOK
	sc, err := scaler.New(o, pool, h)
	if err != nil {
		return err
	}
	svc.Start(ctx, sc, h)
	if err := serveMetrics(ctx, cfg.Metrics.Listen, rec, d.log); err != nil {
		return err
	}
	return app.Run(ctx, pool, sc, d.log, rec)
}

// maintenance runs a mode that does one thing and exits (done = true).
func maintenance(ctx context.Context, res *config.Resolved, f *cliFlags, stderr io.Writer, d deps) (bool, error) {
	cfg := res.Profiles[0].Config
	switch {
	case *f.volumeRollback != "":
		return true, volumeRollback(cfg, *f.volumeRollback, stderr, d)
	case *f.stickyReset:
		return true, stickyReset(ctx, res, d)
	case *f.deleteSet:
		return true, deleteScaleSet(ctx, cfg, d)
	case *f.setupNet:
		return true, rootPhase(ctx, res, *f.check, d)
	}
	return false, nil
}

// runnerStorage sets the scaler's per-job volumes, runner disks and
// cloned volumes.
func runnerStorage(ctx context.Context, cfg *config.Config, pool ci.Pool, o *scaler.Options, d deps) error {
	var err error
	if o.JobVolumes, err = jobVolumes(cfg, d); err != nil {
		return err
	}
	if o.Disk, err = runnerDisk(cfg, stateDir(d.env, d.mkdir), d); err != nil {
		return err
	}
	o.Volumes, err = runnerVolumes(ctx, cfg, pool, d)
	return err
}

// serveMetrics serves /metrics, /healthz and /readyz on listen ("" = off).
func serveMetrics(ctx context.Context, listen string, rec *metrics.Recorder, log *slog.Logger) error {
	if listen == "" {
		return nil
	}
	addr, err := rec.Serve(ctx, listen, log)
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	log.Info("metrics listening", "addr", addr, "paths", "/metrics /healthz /readyz")
	return nil
}

// services resolves gha-scaleset's host services on the runner network.
func services(ctx context.Context, cfg *config.Config, d deps) (*app.Services, error) {
	if !cfg.UsesCache() && !cfg.UsesForwarder() {
		return app.NewServices(ctx, cfg, app.Host{}, d.log)
	}
	nets, err := d.links()
	if err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	return app.NewServices(ctx, cfg, app.Host{Nets: nets, HostDNS: d.hostDNS(), Controls: d.controls(cfg), IPT: d.iptables}, d.log)
}

// setup is gha-scaleset's start as root: the root phase in-process, then
// with `user:` the unprivileged child (done = it ran; its exit is ours).
// -check runs the root phase's checks only and never drops.
func setup(ctx context.Context, res *config.Resolved, f *cliFlags, d deps) (bool, error) {
	if !d.root() || d.child() {
		return false, nil
	}
	if err := rootPhase(ctx, res, *f.check, d); err != nil || *f.check {
		return false, err
	}
	return dropPrivileges(res, *f.path, d)
}

// rootPhase is gha-scaleset's root phase: the runner network and firewall,
// the cloned volumes' images and pool checks, then (not with -check) the
// runner slices for limits.* and mins and the volumes' staging mounts.
func rootPhase(ctx context.Context, res *config.Resolved, check bool, d deps) error {
	cfg := res.Profiles[0].Config
	if err := setupNetwork(ctx, cfg, check, d); err != nil || check {
		if err == nil {
			err = setupClones(cfg, true, d)
		}
		return err
	}
	if err := setupClones(cfg, false, d); err != nil {
		return err
	}
	x := d.systemctl
	if x == nil {
		x = app.Systemctl
	}
	if err := app.SetupSlices(res, x, d.log); err != nil {
		return err
	}
	var st stage.Stager = stage.Host{Dir: d.stages()}
	if d.stager != nil {
		st = d.stager(d.stages())
	}
	return app.StageVolumes(res, st, d.stages())
}

// setupNetwork is gha-scaleset's root phase for the network: the engine
// network and the GHA-CI / GHA-CI-IN chains, with the host services' ports.
func setupNetwork(ctx context.Context, cfg *config.Config, check bool, d deps) error {
	nets, err := d.newNets()
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	_, err = netsetup.Setup(ctx, netsetup.Options{
		Network: cfg.Run.Network, Allow: cfg.Network.Allow, Check: check,
		Ports: func(gw netip.Addr, allow []netfw.Allow) ([]netfw.HostPort, error) { return hostPorts(cfg, gw, allow) },
		Nets:  nets, Host: d.host, Run: d.iptables, Log: d.log,
	})
	return err
}

// hostPorts are the gateway ports runners need (registry cache, DNS
// forwarder, a registry mirror on the gateway), or why the config's
// addresses don't fit this network.
func hostPorts(cfg *config.Config, gw netip.Addr, allow []netfw.Allow) ([]netfw.HostPort, error) {
	e, err := cfg.Endpoints(gw)
	if err != nil {
		return nil, err
	}
	if !cfg.MirrorReachable(gw, allow) {
		return nil, fmt.Errorf("runner.registryMirror %s is a private address runners can't reach (firewall); use the bridge IP %s, add it to network.allow, "+
			"or drop it (registry cache: registryCache + runner.registries)", cfg.Run.RegistryMirror, gw)
	}
	ports := e.HostPorts()
	if p := cfg.MirrorPort(gw); p != 0 && !slices.Contains(ports, netfw.HostPort{Port: p, Proto: "tcp"}) {
		ports = append(ports, netfw.HostPort{Port: p, Proto: "tcp"})
	}
	return ports, nil
}

// hubOpts are what the hub takes besides the config.
type hubOpts struct {
	adm *app.Admission // nil = the hub's default admission
	app.RunnerHost
}

// runnerHost resolves the host facts runner specs need: resolvers, the
// start volumes (staged by the root phase), the runner disks' root, and
// the disk IO limits apply to (only with a limit set, as gha-scaleset:
// the disk images' when capped, else Docker's root).
func runnerHost(res *config.Resolved, dns []string, d deps) (app.RunnerHost, error) {
	p := res.Profiles[0]
	cfg := p.Config
	rh := app.RunnerHost{DNS: dns, Slice: app.RunnerSlice(res), JobVolumes: jobvol.FromConfig(cfg), StageDir: d.stages()}
	clones, err := clonemgr.Volumes(cfg)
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

// newBackend builds the backend of runner.runtime over the engine and
// checks it and the runner image (contract, runtime label).
func newBackend(ctx context.Context, res *config.Resolved, d deps) (app.Backend, error) {
	bs, err := newBackends(ctx, res, d)
	if err != nil {
		return nil, err
	}
	return bs[0], nil
}

// newBackends opens the engine and builds runner.runtime's backend first,
// checked (preflight, runner image), then the other runtimes' (their
// running leftovers are adopted, never started).
func newBackends(ctx context.Context, res *config.Resolved, d deps) ([]app.Backend, error) {
	cfg := res.Profiles[0].Config
	rt, err := app.RuntimeOf(cfg.Run.Runtime)
	if err != nil {
		return nil, err
	}
	ho, err := hostOptions(res, d)
	if err != nil {
		return nil, err
	}
	e, err := d.newEngine()
	if err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	a := cfg.Run.ImageAuth // runner.imageAuth: the adapter pulls runner.image with it; runners never see it
	o := engine.Options{Engine: e, Image: cfg.Run.Image, Prefix: d.prefix, StateDir: stateDir(d.env, d.mkdir),
		ImageAuth: engine.ImageAuth{Username: a.Username, Password: a.Password}, KeepPrefix: app.KeepPrefix,
		PrivilegeGain: true} // jobs use sudo, as under gha-scaleset; the runtime's confinement still holds
	bo := app.BackendOptions{Engine: o, Host: ho}
	out := make([]app.Backend, 0, len(app.Runtimes))
	for _, r := range append([]app.Runtime{rt}, app.Runtimes...) {
		if len(out) > 0 && r.Name == rt.Name {
			continue
		}
		b, err := r.New(bo)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	if err := out[0].Preflight(ctx); err != nil {
		return nil, fmt.Errorf("runner.runtime %s: preflight: %w", rt.Name, err)
	}
	if ii, ok := e.(app.ImageInspector); ok {
		if err := app.CheckImage(ctx, ii, cfg.Run.Image, rt.Name, github.Contract); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func asBackends(bs []app.Backend) []sandbox.Backend {
	out := make([]sandbox.Backend, len(bs))
	for i, b := range bs {
		out[i] = b
	}
	return out
}

// newHub builds the backend and starts the hub over it (adopting runners
// a previous process left running).
func newHub(ctx context.Context, res *config.Resolved, ho hubOpts, d deps) (*hub.Hub, app.Backend, error) {
	cfg := res.Profiles[0].Config
	bs, err := newBackends(ctx, res, d)
	if err != nil {
		return nil, nil, err
	}
	b := bs[0]
	rt, _ := app.RuntimeFor(cfg) // newBackends resolved it
	app.WarnEscapable(d.log, rt)
	reg, err := sandbox.NewRegistry(asBackends(bs)...)
	var h *hub.Hub
	if err == nil {
		hc := app.HubConfig(cfg, reg, rt, ho.RunnerHost)
		if ho.adm != nil {
			hc.Admission = ho.adm
		}
		h, err = hub.New(hc)
	}
	if err != nil {
		return nil, nil, err
	}
	rep := h.Start(ctx)
	d.log.Info("hub started", "adopted", len(rep.Adopted), "reaped", len(rep.Reaped), "errors", len(rep.Errors))
	return h, b, errors.Join(rep.Errors...)
}

func openPool(ctx context.Context, cfg *config.Config, d deps) (ci.Pool, error) {
	spec := cfg.PoolSpec(app.Profile, version)
	if d.openPool != nil {
		return d.openPool(ctx, spec)
	}
	drv, err := ci.Get(github.Name)
	if err != nil {
		return nil, err
	}
	return drv.Open(ctx, spec)
}

// stickyReset drops the kept runner state (runner.sticky) and exits, as
// gha-scaleset's -sticky-reset. A runner that is up keeps its state until
// it is removed.
func stickyReset(ctx context.Context, res *config.Resolved, d deps) error {
	cfg := res.Profiles[0].Config
	if !cfg.Run.Sticky.Enabled {
		fmt.Fprintf(d.stdout, "profile %s: runner.sticky is off, nothing to reset\n", config.DefaultProfile)
		return nil
	}
	b, err := newBackend(ctx, res, d)
	if err == nil {
		err = app.ResetKept(cfg, b)(ctx)
	}
	if err != nil {
		return fmt.Errorf("profile %s: %w", config.DefaultProfile, err)
	}
	fmt.Fprintf(d.stdout, "profile %s: sticky state %s dropped\n", config.DefaultProfile, app.StickyKey(config.DefaultProfile, cfg.Name))
	return nil
}

// deleteScaleSet deletes the scale set from GitHub and exits, as
// gha-scaleset's -delete-scaleset: no root phase, no runners, no metrics.
func deleteScaleSet(ctx context.Context, cfg *config.Config, d deps) error {
	pool, err := openPool(ctx, cfg, d)
	if err == nil {
		err = pool.Delete(ctx)
	}
	if err != nil {
		return fmt.Errorf("profile %s: delete scale set %s: %w", config.DefaultProfile, cfg.Name, err)
	}
	fmt.Fprintf(d.stdout, "profile %s: scale set %s deleted\n", config.DefaultProfile, cfg.Name)
	return nil
}
