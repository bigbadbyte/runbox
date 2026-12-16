// Command sandbox-adapter-gha runs GitHub Actions runners as sandboxes
// (sysbox, or confined runc: runner.runtime) through the sandbox hub
// (RFC 061): every profile's scale set (root and aux.<name>) in one process.
//
//	sandbox-adapter-gha [-config file.yaml] [--<key> value ...] [--aux.<profile>.<key> value ...] [-profile p,...] [-check]
//	sandbox-adapter-gha ... -setup-network [-check]   # as root: runner network + firewall, runner slices
//	sandbox-adapter-gha -version | -print-schema | ... -print-config
//	sandbox-adapter-gha dns | dns-config -key k | registry-cache | registry-cache-storage [-owner u] |
//	  registry-cache-config -key k [config flags]     # host services (units runbox-dns, runbox-registry-cache)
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
	"slices"
	"syscall"

	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/diskimg"
	"github.com/bigbadbyte/runbox/adapters/ci/hostnet"
	"github.com/bigbadbyte/runbox/adapters/ci/metrics"
	"github.com/bigbadbyte/runbox/adapters/ci/netfw"
	"github.com/bigbadbyte/runbox/adapters/ci/netsetup"
	"github.com/bigbadbyte/runbox/adapters/ci/netsetup/dockernet"
	"github.com/bigbadbyte/runbox/adapters/ci/privdrop"
	"github.com/bigbadbyte/runbox/adapters/ci/stage"
	"github.com/bigbadbyte/runbox/buildinfo"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/engine/docker"
)

// version is the build's (buildinfo.Version, set by scripts/build.sh); a
// variable so tests can pin it.
var version = buildinfo.Version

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
	log        *slog.Logger                        // until the config sets logLevel/logFormat; nil = from the config
	level      *slog.LevelVar                      // d.log's level (logLevel reloads live); nil with a given log
	grow       func(diskimg.Image) (string, error) // cloned volume image growth; nil = diskimg.Grow
	newLinks   func() (app.Nets, error)            // runner network and container IPs; nil = dockernet
	hostDNS    func() []netip.Addr                 // the host's upstream DNS (forwarder fallback)
	ioDevice   func(string) (string, error)        // disk of a path, for IO limits; nil = app.IODevice
	systemctl  func(...string) error               // runner slices (-setup-network); nil = app.Systemctl
	controls   func(*config.Config) app.Controls   // registry cache and DNS forwarder clients
	stageDir   string                              // volume staging mounts; "" = stage.Dir
	stager     func(dir string) stage.Stager       // root phase; nil = stage.Host
	checker    func(dir string) stage.Stager       // main process; nil = stage.Checker
	privs                                          // user: (drop.go)
	clonesDeps                                     // cloned volumes (clones.go)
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
	if err := bootstrapFetch(context.Background(), args, *d); err != nil {
		return nil, nil, err
	}
	res, err := loadConfig(fs, f, args, d.env)
	if err != nil {
		return nil, nil, fmt.Errorf("config: %w", err)
	}
	if oneShot(f, res, d.stdout) {
		return f, nil, nil
	}
	startLogger(d.stdout, res, d)
	for _, n := range config.Deprecations() {
		d.log.Warn("deprecated config", "note", n)
	}
	return f, res, nil
}

func run(ctx context.Context, args []string, stderr io.Writer, d deps) error {
	if err := applyProfile(prof); err != nil {
		return fmt.Errorf("profile: %w", err)
	}
	if err := selectInstance(args, &d); err != nil {
		return fmt.Errorf("instance: %w", err)
	}
	m, args := parseSvcMode(args)
	if done, err := runService(ctx, m, args, stderr, d); done {
		return err
	}
	f, res, err := prepareRun(args, stderr, &d)
	if err != nil || res == nil {
		return err
	}
	if done, err := maintenance(ctx, res, f, stderr, d); done {
		return err
	}
	if done, err := setup(ctx, res, f, args, d); done || err != nil {
		return err
	}
	return runDaemon(ctx, res, runParts{f: f, args: args}, stderr, d)
}

// runDaemon builds admission, host services, hub and pools, then serves
// (or, with -check, reports the pools).
func runDaemon(ctx context.Context, res *config.Resolved, rp runParts, stderr io.Writer, d deps) error {
	var err error
	if rp.adm, err = app.NewAdmission(res); err != nil {
		return err
	}
	if rp.svc, err = services(ctx, res, d); err != nil {
		return err
	}
	bs, e, err := newBackends(ctx, res, d) // resolves runner.runtime auto
	if err != nil {
		return err
	}
	phs, err := profileHosts(res, rp.svc, d)
	if err != nil {
		return err
	}
	b, err := newHub(ctx, res, hubOpts{adm: rp.adm, profiles: phs, backends: bs, eng: e}, d)
	if err != nil {
		return err
	}
	defer b.hub.Close()
	if rp.pools, err = openPools(ctx, res, d); err != nil {
		return err
	}
	if *rp.f.check {
		for _, p := range rp.pools {
			fmt.Fprintln(stderr, "ok:", p.Info().Name)
		}
		return nil
	}
	return serve(ctx, res, b, rp, d)
}

// maintenance runs a mode that does one thing and exits (done = true).
// The ones acting on scale sets need an explicit -profile list, as in
// gha-scaleset.
func maintenance(ctx context.Context, res *config.Resolved, f *cliFlags, stderr io.Writer, d deps) (bool, error) {
	if (*f.deleteSet || *f.stickyReset || *f.volumeRollback != "") && *f.only == "" {
		return true, errors.New("-delete-scaleset, -sticky-reset and -volume-rollback need an explicit -profile list")
	}
	switch {
	case *f.volumeRollback != "":
		return true, volumeRollback(res, *f.volumeRollback, stderr, d)
	case *f.stickyReset:
		return true, stickyReset(ctx, res, d)
	case *f.deleteSet:
		return true, deleteScaleSets(ctx, res, d)
	case *f.checkRuntimes:
		return true, checkRuntimes(ctx, res, d)
	case *f.setupNet:
		return true, rootPhase(ctx, res, *f.check, d)
	}
	return false, nil
}

// serveMetrics serves /metrics, /healthz and /readyz on listen ("" = off).
func serveMetrics(ctx context.Context, listen string, reg *metrics.Registry, log *slog.Logger) error {
	if listen == "" {
		return nil
	}
	addr, err := reg.Serve(ctx, listen, log)
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	log.Info("metrics listening", "addr", addr, "paths", "/metrics /healthz /readyz")
	return nil
}

// services resolves gha-scaleset's host services on the runner network.
func services(ctx context.Context, res *config.Resolved, d deps) (*app.Services, error) {
	if !app.UsesServices(res) {
		return app.NewServices(ctx, res, app.Host{}, d.log)
	}
	nets, err := d.links()
	if err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	ctl := d.controls(res.Profiles[0].Config) // the services' keys are root keys
	return app.NewServices(ctx, res, app.Host{Nets: nets, HostDNS: d.hostDNS(), Controls: ctl, IPT: d.iptables}, d.log)
}

// setup is gha-scaleset's start as root: the root phase in-process, then
// with `user:` the unprivileged child (done = it ran; its exit is ours).
// -check runs the root phase's checks only and never drops.
func setup(ctx context.Context, res *config.Resolved, f *cliFlags, args []string, d deps) (bool, error) {
	if !d.root() || d.child() {
		return false, nil
	}
	if err := rootPhase(ctx, res, *f.check, d); err != nil || *f.check {
		return false, err
	}
	return dropPrivileges(ctx, res, reloadSpec{cfgPath: *f.path, args: args}, d)
}

// rootPhase is gha-scaleset's root phase: the runner network and firewall,
// the cloned volumes' images and pool checks, then (not with -check) the
// runner slices for limits.* and mins and the volumes' staging mounts.
func rootPhase(ctx context.Context, res *config.Resolved, check bool, d deps) error {
	if err := setupNetwork(ctx, res, check, d); err != nil || check {
		if err == nil {
			err = setupClones(res, true, d)
		}
		return err
	}
	if err := setupClones(res, false, d); err != nil {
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
// network (runner.network and network.allow are root keys: one for all
// profiles) and the GHA-CI / GHA-CI-IN chains, with the host services'
// ports every profile's runners need.
func setupNetwork(ctx context.Context, res *config.Resolved, check bool, d deps) error {
	nets, err := d.newNets()
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	cfg := res.Profiles[0].Config
	_, err = netsetup.Setup(ctx, netsetup.Options{
		Network: cfg.Run.Network, Allow: cfg.Network.Allow, Check: check,
		Ports: func(gw netip.Addr, allow []netfw.Allow) ([]netfw.HostPort, error) {
			return allHostPorts(res, gw, allow)
		},
		Nets: nets, Host: d.host, Run: d.iptables, Log: d.log,
	})
	return err
}

// allHostPorts are every profile's hostPorts, each once.
func allHostPorts(res *config.Resolved, gw netip.Addr, allow []netfw.Allow) ([]netfw.HostPort, error) {
	var out []netfw.HostPort
	for _, p := range res.Profiles {
		ports, err := hostPorts(p.Config, gw, allow)
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.ID, err)
		}
		for _, hp := range ports {
			if !slices.Contains(out, hp) {
				out = append(out, hp)
			}
		}
	}
	return out, nil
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
