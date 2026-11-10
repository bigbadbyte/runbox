// gha-scaleset: GitHub Actions runner scale set backed by ephemeral, Sysbox-isolated
// Docker containers. One container per job; each has its own dockerd.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/ci"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/diskimg"
	_ "github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/driver/github" // registers driver "github"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/metrics"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/privdrop"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/regcache"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
)

var version = "dev"

func main() {
	fs := flag.NewFlagSet("gha-scaleset", flag.ExitOnError)
	cfgPath := fs.String("config", "", "YAML config file (optional; every key can also be given as a flag below)")
	check := fs.Bool("check", false, "validate config, docker, runner network + firewall (installed rules == config), registry cache and GitHub credentials, then exit")
	killBusy := fs.Bool("kill-busy-on-exit", false, "on shutdown also remove runners that are running a job")
	deleteSet := fs.Bool("delete-scaleset", false, "delete the selected profiles' scale sets from GitHub and exit (requires -profile)")
	printSchema := fs.Bool("print-schema", false, "print the config JSON Schema and exit")
	printConfig := fs.Bool("print-config", false, "print the effective per-profile config and exit")
	showVersion := fs.Bool("version", false, "print version and exit")
	only := fs.String("profile", "", "comma-separated profiles to act on (default: all active). Profiles: \"default\" (root) and aux.<name>")
	apply := config.Flags(fs)
	fs.Usage = func() {
		out := fs.Output()
		fmt.Fprintf(out, "gha-scaleset %s: GitHub Actions runner scale sets on Docker + Sysbox\n\n"+
			"Usage: gha-scaleset [-config file.yaml] [--<option> value ...] [--aux.<profile>.<option> value ...]\n"+
			"       gha-scaleset registry-cache -config file.yaml          registry cache service (gha-registry-cache.service)\n"+
			"       gha-scaleset registry-cache-storage [-owner u] -config f  root: create/grow/mount the cache disk image (gha-registry-cache-storage.service)\n"+
			"       gha-scaleset registry-cache-config -config f -key k    print one resolved registryCache value (scripts)\n"+
			"Old names (< 0.6.0) still work: gateway, gateway-config, gateway: in YAML, --gateway.*, GHA_SCALESET_GATEWAY_*.\n\n"+
			"Every config key is also a flag (--<dotted.key>) and an env variable (GHA_SCALESET_<KEY>,\n"+
			"dots -> underscores). Precedence: defaults < config file < env < flags.\n"+
			"Schema: gha-scaleset -print-schema. Effective config: gha-scaleset -print-config ...\n\n", version)
		fmt.Fprint(out, config.ProfileRulesHelp())
		fmt.Fprint(out, "\n"+config.VolumesHelp())
		fmt.Fprint(out, "\n"+config.PlatformHelp())
		fmt.Fprint(out, "\nOptions:\n")
		fs.PrintDefaults()
	}
	// `gha-scaleset registry-cache [flags]` (alias: gateway): the registry cache service.
	// `gha-scaleset registry-cache-config -config f -key k`: print one resolved
	// registry cache value (for deploy/registry-cache-storage.sh; no secrets).
	osArgs := os.Args[1:]
	cacheMode := len(osArgs) > 0 && (osArgs[0] == "registry-cache" || osArgs[0] == "gateway")
	// `gha-scaleset registry-cache-storage -config f [-owner user]`: root
	// ExecStartPre of the registry cache unit (dir + disk image).
	storageMode, storageOwner := false, "gha-registry-cache"
	if len(osArgs) > 0 && osArgs[0] == "registry-cache-storage" {
		storageMode, cacheMode = true, true
		var rest []string
		for i := 1; i < len(osArgs); i++ {
			if osArgs[i] == "-owner" && i+1 < len(osArgs) {
				storageOwner = osArgs[i+1]
				i++
				continue
			}
			rest = append(rest, osArgs[i])
		}
		osArgs = rest
	}
	cacheKey := ""
	if cacheMode && !storageMode { // storageMode already consumed its subcommand
		osArgs = osArgs[1:]
	}
	if len(osArgs) > 0 && (osArgs[0] == "registry-cache-config" || osArgs[0] == "gateway-config") {
		cacheMode = true
		var rest []string
		for i := 1; i < len(osArgs); i++ {
			if osArgs[i] == "-key" && i+1 < len(osArgs) {
				cacheKey = osArgs[i+1]
				i++
				continue
			}
			rest = append(rest, osArgs[i])
		}
		osArgs = rest
	}
	osArgs = config.RenameDeprecatedArgs(osArgs)
	if err := config.CheckRemovedArgs(osArgs); err != nil {
		fatalConfig(err)
	}
	args, auxFlags, err := config.ExtractAuxArgs(osArgs)
	if err != nil {
		fatalConfig(err)
	}
	args, volFlags, err := config.RootVolumeArgs(args)
	if err != nil {
		fatalConfig(err)
	}
	_ = fs.Parse(args)

	switch {
	case *showVersion:
		fmt.Println(version)
		return
	case *printSchema:
		os.Stdout.Write(config.Schema())
		return
	}

	if privdrop.IsChild() {
		config.Handed = privdrop.TakeHandoff()
	}
	cfg := config.Default()
	if *cfgPath != "" {
		if err := config.LoadFile(cfg, *cfgPath); err != nil {
			fatalConfig(err)
		}
	}
	if err := config.ApplyEnv(cfg, os.LookupEnv); err != nil {
		fatalConfig(err)
	}
	if err := apply(cfg); err != nil {
		fatalConfig(err)
	}
	volEnv, err := config.RootVolumeEnv(os.Environ())
	if err != nil {
		fatalConfig(err)
	}
	if err := config.ApplyRootVolumes(cfg, volEnv, volFlags); err != nil {
		fatalConfig(err)
	}
	auxEnv, err := config.AuxEnv(os.Environ())
	if err != nil {
		fatalConfig(err)
	}
	resolve := config.Resolve
	if cacheMode {
		resolve = config.ResolveWithoutSecrets
	}
	res, err := resolve(cfg, auxEnv, auxFlags)
	if err != nil {
		fatalConfig(err)
	}
	if cacheKey != "" {
		v, err := cacheValue(res, cacheKey)
		if err != nil {
			fatalConfig(err)
		}
		fmt.Println(v)
		return
	}
	if cacheMode {
		clog := newLogger(res.LogLevel, res.LogFormat)
		for _, d := range config.Deprecations() {
			clog.Warn("deprecated config", "note", d)
		}
		if storageMode {
			if err := prepareCacheStorage(res, clog, storageOwner); err != nil {
				fmt.Fprintln(os.Stderr, "registry-cache-storage:", err)
				os.Exit(1)
			}
			return
		}
		if err := runRegistryCache(res, clog); err != nil {
			fmt.Fprintln(os.Stderr, "registry-cache:", err)
			os.Exit(1)
		}
		return
	}
	if err := selectProfiles(res, *only); err != nil {
		fatalConfig(err)
	}
	if *printConfig {
		fmt.Print(config.Dump(res))
		return
	}
	if *deleteSet && *only == "" {
		fatalConfig(errors.New("-delete-scaleset needs an explicit -profile list"))
	}
	log := newLogger(res.LogLevel, res.LogFormat)
	for _, d := range config.Deprecations() {
		log.Warn("deprecated config", "note", d)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if !*deleteSet {
		// rfc GHA-009: privileged setup, then (with user:) re-run unprivileged.
		dk, err := runtime.NewDocker()
		if err != nil {
			log.Error("docker client", "err", err)
			os.Exit(1)
		}
		sl, err := rootPhase(ctx, dk, res, log, *check)
		if err != nil {
			log.Error("setup", "err", err)
			os.Exit(1)
		}
		runnerSlices = sl
		if !*check {
			if code, dropped := dropPrivileges(res, log, *cfgPath); dropped {
				os.Exit(code)
			}
		}
		logCaps(log)
	}

	var rec *metrics.Recorder
	if res.MetricsListen != "" && !*check && !*deleteSet {
		rec = metrics.New(version, metricsOptions(res.Metrics))
		if res.RegistryCache.Enabled {
			gwReg := prometheus.NewRegistry()
			gwReg.MustRegister(metrics.NewRegistryCacheCollector(regcache.NewClient(res.RegistryCache.Control)))
			rec.AddSegment("registry_cache", gwReg)
		}
		addr, err := rec.Serve(ctx, res.MetricsListen, log)
		if err != nil {
			log.Error("metrics listener", "err", err)
			os.Exit(1)
		}
		log.Info("metrics listening", "addr", addr, "paths", "/metrics /healthz /readyz")
	}

	if err := runAll(ctx, res, log, rec, *check, *killBusy, *deleteSet); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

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
		var miss []string
		for n := range want {
			miss = append(miss, n)
		}
		return fmt.Errorf("-profile: unknown or inactive profile(s) %s (active: %s)", strings.Join(miss, ","), strings.Join(res.Names(), ","))
	}
	res.Profiles = keep
	return nil
}

// runAll runs every profile concurrently. Preflight (docker runtime, network,
// image, cache dir, GitHub credentials) must pass for ALL profiles before any
// listener starts; after that a profile that fails only retries itself.
func runAll(ctx context.Context, res *config.Resolved, log *slog.Logger, rec *metrics.Recorder, checkOnly, killBusy, deleteSet bool) error {
	dk, err := runtime.NewDocker()
	if err != nil {
		return fmt.Errorf("docker client: %w", err)
	}
	type prepared struct {
		p    config.Profile
		pool ci.Pool
		log  *slog.Logger
	}
	var ready []prepared
	var errs []error
	for _, p := range res.Profiles {
		plog := log.With("profile", p.ID, "driver", p.Driver)
		pool, err := prepare(ctx, dk, p, plog)
		if err != nil {
			errs = append(errs, fmt.Errorf("profile %s: %w", p.ID, err))
			continue
		}
		plog.Info("preflight ok", "url", p.URL, "pool", p.Config.Name, "runtime", p.Run.Runtime,
			"network", p.Run.Network, "image", p.Run.Image)
		ready = append(ready, prepared{p, pool, plog})
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if res.RegistryCache.Enabled {
		if err := probeCache(ctx, res, log); err != nil {
			// Not fatal: runners fall back to direct pulls; start order of
			// gha-registry-cache and gha-scaleset must not matter.
			log.Warn("registry cache check failed; runners will pull directly until it works", "err", err)
		} else {
			log.Info("registry cache ok", "listen", res.RegistryCache.Listen)
		}
	}
	if checkOnly {
		return nil
	}

	gw := newCacheLink(res, log)
	if gw != nil {
		go gw.syncLoop(ctx)
	}
	rm := newResMetrics(rec, dk, res.Metrics, log)
	go rm.diskLoop(ctx)
	activeResMetrics = rm
	// Root maxRunners caps all profiles together; per-profile maxRunners caps each.
	budget := scaler.NewBudget(res.GlobalMax)
	ledger, err := newLedger(res, log)
	if err != nil {
		return err
	}
	activeLedger = ledger
	if ledger != nil {
		go ledgerMetrics(ctx, ledger, rec)
	}
	rec.SetGlobalMax(res.GlobalMax)
	rec.SetReady()
	running, _ := dk.CountManaged(ctx)
	log.Info("runner bounds", "globalMin", res.GlobalMin, "globalMax", res.GlobalMax,
		"profiles", strings.Join(res.Names(), ","), "alreadyRunning", running)
	var wg sync.WaitGroup
	errc := make(chan error, len(ready))
	for _, r := range ready {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pm := rec.Profile(r.p.ID, r.p.Config.Name)
			pm.Limits(r.p.MinRunners, r.p.MaxRunners)
			if err := runProfile(ctx, dk, r.p, r.pool, r.log, budget, pm, rec, killBusy, deleteSet, gw); err != nil && !errors.Is(err, context.Canceled) {
				errc <- fmt.Errorf("profile %s: %w", r.p.ID, err)
			}
		}()
	}
	wg.Wait()
	close(errc)
	for e := range errc {
		errs = append(errs, e)
	}
	return errors.Join(errs...)
}

func prepare(ctx context.Context, dk *runtime.Docker, p config.Profile, log *slog.Logger) (ci.Pool, error) {
	drv, err := ci.Get(p.Driver)
	if err != nil {
		return nil, err
	}
	if err := dk.Preflight(ctx, p.Run.Runtime, p.Run.Network, p.Run.Image, false); err != nil {
		return nil, err
	}
	if err := dk.CheckContract(ctx, p.Run.Image, drv.Image().Contract); err != nil {
		return nil, err
	}
	for _, name := range config.PredefinedVolumes {
		v := p.Volumes.Get(name)
		if v.HostPath == "" {
			continue
		}
		if st, err := os.Stat(v.HostPath); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("volumes.%s.hostPath %s must be an existing directory (owned by %d:%d)", name, v.HostPath, runtime.RunnerUID, runtime.RunnerGID)
		}
	}
	if caps := config.HostCapabilities(); !caps.StagedMounts && p.Volumes.Shared().HostPath != "" {
		slog.Warn("volumes.shared is mounted WITHOUT nosuid,nodev on this OS (Linux-only hardening)", "os", caps.OS, "profile", p.ID)
	}
	for _, x := range p.Volumes.Extra() {
		if _, err := os.Stat(x.HostPath); err != nil {
			return nil, fmt.Errorf("volumes.%s.hostPath: %w", x.Name, err)
		}
		if x.Unsafe {
			slog.Warn("UNSAFE volume: runners get host access through it", "profile", p.ID, "volume", x.Name,
				"hostPath", x.HostPath, "mountPath", x.MountPath, "mode", x.Mode)
		}
	}
	owner := runtime.OwnerKey(p.ID, p.Config.Name)
	pool, err := drv.Open(ctx, ci.PoolSpec{
		Profile: p.ID, Name: p.Config.Name, Labels: p.AllLabels(), MaxRunners: p.MaxRunners,
		Group: p.RunnerGroup, URL: p.URL, Version: version,
		Credentials: ci.Credentials{AppID: p.App.ClientID, InstallationID: p.App.InstallationID, PrivateKey: p.App.PrivateKey, Token: p.Token},
		LiveRunners: func(ctx context.Context) (int, error) {
			cs, err := dk.List(ctx, owner)
			return len(cs), err
		},
	})
	if err != nil {
		return nil, err
	}
	if lp, ok := pool.(interface{ WithLogger(*slog.Logger) }); ok {
		lp.WithLogger(log)
	}
	return pool, nil
}

func fatalConfig(err error) {
	fmt.Fprintln(os.Stderr, "config:", err)
	os.Exit(2)
}

// runProfile owns one profile for the lifetime of the process: one Scaler
// (runner lifecycle, budget slots, watchers, housekeeping) created and adopted
// once, and the CI session, which is the only part retried on errors (CI
// system down, revoked credentials, rate limit), with backoff. Busy runners
// keep exactly one budget slot across any number of reconnects (rfc GHA-004).
// Errors only restart this profile's session and never affect other profiles.
func runProfile(ctx context.Context, dk runtime.Runtime, p config.Profile, pool ci.Pool,
	log *slog.Logger, budget *scaler.Budget, pm *metrics.Profile, rec *metrics.Recorder, killBusy, deleteSet bool, gw *cacheLink) error {

	if deleteSet {
		return pool.Delete(ctx)
	}
	sc, err := newScaler(p, pool, dk, log, budget, pm, rec, gw)
	if err != nil {
		return err
	}
	if err := sc.Adopt(ctx); err != nil {
		return err
	}
	gw.track(sc)
	activeResMetrics.track(p.ID, p.Config.Name, sc)
	sc.CleanupStaleSlots()
	defer sc.Shutdown(context.WithoutCancel(ctx), killBusy)

	// Housekeeping runs for the whole profile lifetime: timeouts, pending
	// removals and (while online) reconcile, independent of the session.
	hctx, stop := context.WithCancel(ctx)
	var hk sync.WaitGroup
	hk.Add(1)
	go func() {
		defer hk.Done()
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-hctx.Done():
				return
			case <-t.C:
				if err := sc.Tick(hctx); err != nil && hctx.Err() == nil {
					log.Warn("housekeeping", "err", err)
				}
			}
		}
	}()
	defer func() { stop(); hk.Wait() }() // joined before Shutdown (LIFO)

	backoff := sessionBackoff
	for {
		err := runSession(ctx, pool, sc, pm)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		pm.Restarted()
		log.Error("CI session ended, reconnecting", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

func jobVolumes(cfg *config.Config) []*runtime.JobVolume {
	var out []*runtime.JobVolume
	for _, kind := range []string{config.VolRepo, config.VolWorkflow} {
		v := cfg.Volumes.Get(kind)
		if v.HostPath == "" {
			continue
		}
		perm, _ := config.ParseMode(v.Mode) // validated at load
		out = append(out, &runtime.JobVolume{Kind: kind, Base: v.HostPath, Mount: v.MountPath,
			ReadOnly: !perm.Write, NoExec: !perm.Exec, M: runtime.HostMounter{}})
	}
	return out
}

// stageDir holds staging mounts that carry volume flags (ro/noexec/...).
const stageDir = "/run/gha-scaleset/stage"

// startMounts builds the mounts applied at container start: the shared volume
// (managed: always nosuid,nodev) and every extra volume, with their mode.
func startMounts(p config.Profile, st runtime.Stager) ([]runtime.VolumeMount, error) {
	var out []runtime.VolumeMount
	add := func(name string, v config.Volume, managed bool, env string) error {
		perm, err := config.ParseMode(v.Mode)
		if err != nil {
			return fmt.Errorf("volumes.%s: %w", name, err)
		}
		caps := config.HostCapabilities()
		f := runtime.Flags{ReadOnly: !perm.Write, NoExec: !perm.Exec, NoSuid: managed && caps.StagedMounts, NoDev: managed && caps.StagedMounts}
		src := v.HostPath
		// Read-only alone is applied by Docker itself; staging is only needed for
		// noexec/nosuid/nodev (Linux only; rejected at config load elsewhere).
		if f.NoExec || f.NoSuid || f.NoDev {
			if src, err = st.Stage(p.ID+"-"+name, v.HostPath, f); err != nil {
				return fmt.Errorf("volumes.%s: %w", name, err)
			}
		}
		out = append(out, runtime.VolumeMount{Source: src, Target: v.MountPath, ReadOnly: !perm.Write, Env: env})
		return nil
	}
	if v := p.Volumes.Shared(); v.HostPath != "" {
		if err := add(config.VolShared, v, true, "RUNNER_SHARED_DIR"); err != nil {
			return nil, err
		}
	}
	for _, x := range p.Volumes.Extra() {
		if err := add(x.Name, x.Volume, false, ""); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// stateDir is where the daemon keeps small state files: systemd's
// $STATE_DIRECTORY (StateDirectory=gha-scaleset), else /var/lib/gha-scaleset
// if writable, else none (state kept in memory only).
func stateDir() string {
	if d := os.Getenv("STATE_DIRECTORY"); d != "" {
		return d
	}
	if err := os.MkdirAll("/var/lib/gha-scaleset", 0o700); err == nil {
		return "/var/lib/gha-scaleset"
	}
	return ""
}

// runnerSlices maps profile ID -> systemd slice for runners (nil = none).
var runnerSlices map[string]string

// activeLedger: the admission ledger shared by all profiles (nil = off).
var activeLedger *scaler.Ledger

// ledgerMetrics exports allocatable/booked every 5 s.
func ledgerMetrics(ctx context.Context, l *scaler.Ledger, rec *metrics.Recorder) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		a, b := l.Allocatable(), l.Booked()
		rec.SetHostCapacity(a.CPUs, a.MemoryMB, a.DiskMB, b.CPUs, b.MemoryMB, b.DiskMB)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// activeResMetrics is set by runAll before profiles start (nil = disabled).
var activeResMetrics *resMetrics

// sessionBackoff is the first delay before reconnecting a failed CI session
// (doubles up to 5 minutes). A variable so tests can shorten it.
var sessionBackoff = 5 * time.Second

// newScaler builds the profile's Scaler from its config.
func newScaler(p config.Profile, pool ci.Pool, dk runtime.Runtime, log *slog.Logger,
	budget *scaler.Budget, pm *metrics.Profile, rec *metrics.Recorder, gw *cacheLink) (*scaler.Scaler, error) {
	cfg := p.Config
	mounts, err := startMounts(p, runtime.HostStager{Dir: stageDir})
	if err != nil {
		return nil, err
	}
	mx := cfg.Run.Resources.Max
	tmpl := runtime.Spec{
		Image:          cfg.Run.Image,
		Runtime:        cfg.Run.Runtime,
		Network:        cfg.Run.Network,
		CPUs:           mx.CPUs,
		MemoryMB:       mx.MemoryMB,
		PidsLimit:      mx.Pids,
		Mounts:         mounts,
		RegistryMirror: cfg.Run.RegistryMirror,
		CgroupParent:   runnerSlices[p.ID],
		IOReadBps:      uint64(mx.IOReadMBps) << 20,
		IOWriteBps:     uint64(mx.IOWriteMBps) << 20,
		IOReadIOPS:     uint64(mx.IOReadIOPS),
		IOWriteIOPS:    uint64(mx.IOWriteIOPS),
	}
	tmpl.CPUShares, tmpl.IOWeight, tmpl.MemoryLowMB = floors(cfg.Run.Resources, activeLedger != nil)
	if tmpl.IOWeight > 0 && !bfqAvailable() {
		// Docker's --blkio-weight is written as io.bfq.weight, which only
		// exists with the BFQ I/O scheduler; without it container start
		// fails ("openat2 .../io.bfq.weight: no such file"). Skip the I/O
		// floor then (CPU and memory floors are unaffected).
		tmpl.IOWeight = 0
		bfqWarnOnce.Do(func() {
			log.Info("I/O weight floor skipped: the BFQ I/O scheduler is not available (runner.resources.min still sets cpu.weight and memory.low)")
		})
	}
	var disk scaler.RunnerDisk
	if mx.DiskMB > 0 {
		disk = runnerDisk{sizeMB: mx.DiskMB, x: diskimg.System}
	}
	if tmpl.IOReadBps > 0 || tmpl.IOWriteBps > 0 || tmpl.IOReadIOPS > 0 || tmpl.IOWriteIOPS > 0 {
		// the device holding runner data: the disk images if capped, else Docker's root
		at := "/var/lib/docker"
		if mx.DiskMB > 0 {
			at = filepath.Dir(diskRoot)
		}
		dev, err := ioDevice(at)
		if err != nil {
			return nil, fmt.Errorf("runner I/O limits: find the disk of %s: %w", at, err)
		}
		tmpl.IODev = dev
	}
	return scaler.New(scaler.Options{
		Metrics:         pm,
		BudgetMetrics:   func(used int) { rec.SetGlobalUsed(used) },
		BeforeRemove:    activeResMetrics.beforeRemove(p.ID, cfg.Name),
		Jobs:            scaler.OpenJobStore(stateDir(), runtime.OwnerKey(p.ID, cfg.Name)),
		Profile:         p.ID,
		Budget:          budget,
		Ledger:          activeLedger,
		Need:            needOf(cfg.Run.Resources),
		Priority:        cfg.Run.Priority,
		MaxWait:         cfg.Run.Resources.MaxWait.Duration,
		JobVolumes:      jobVolumes(cfg),
		ScaleSetName:    cfg.Name,
		MinRunners:      cfg.MinRunners,
		MaxRunners:      cfg.MaxRunners,
		NamePrefix:      cfg.Run.NamePrefix,
		MaxLifetime:     cfg.Run.MaxLifetime.Duration,
		IdleTimeout:     cfg.Run.IdleTimeout.Duration,
		Logger:          log.With("component", "scaler"),
		RegistryCache:   gw.client(p),
		CacheURL:        gw.url(),
		CacheRegistries: gw.registries(p),
		Disk:            disk,
		Template:        tmpl,
	}, pool, dk), nil
}

// runSession runs one CI session (listener) against the long-lived Scaler.
// The scaler starts runners only while a session is up.
func runSession(ctx context.Context, pool ci.Pool, sc *scaler.Scaler, pm *metrics.Profile) error {
	sc.SetOnline(true)
	pm.ListenerUp(true)
	defer func() {
		sc.SetOnline(false)
		pm.ListenerUp(false)
	}()
	return pool.Run(ctx, sc)
}

func newLogger(level, format string) *slog.Logger {
	var lvl slog.Level
	_ = lvl.UnmarshalText([]byte(level))
	opts := &slog.HandlerOptions{Level: lvl}
	if format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}

// floors maps runner.resources.min to the kernel floors (rfc GHA-011):
// cpu.weight via shares, 1024 per guaranteed CPU (like kubelet for
// requests), io.weight 100 per guaranteed CPU (10..1000), memory.low.
//
// When admission is on (any profile has a min), every runner gets explicit
// shares, runners without a min those of a min of 0.1 CPU: OCI runtimes map
// shares to cpu.weight differently (measured: runc 1024 -> 100, 12288 ->
// 742; sysbox-runc linear, 1024 -> 39, 12288 -> 469) and a runner left at
// the runtime default (weight 100) would outweigh a 1-CPU min under
// sysbox. With explicit shares everywhere the weights stay proportional
// among runners whatever the mapping. Without admission: runtime defaults,
// exactly as before.
func floors(r config.Resources, admission bool) (cpuShares int64, ioWeight uint16, memLowMB int64) {
	c := r.Min.CPUs
	if c <= 0 && admission {
		c = 0.1
	}
	if c > 0 {
		cpuShares = max(2, int64(c*1024+0.5))
		ioWeight = uint16(min(1000, max(10, int64(c*100+0.5))))
	}
	return cpuShares, ioWeight, r.Min.MemoryMB
}
