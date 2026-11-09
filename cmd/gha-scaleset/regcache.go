package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/diskimg"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/privdrop"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/regcache"
)

// runRegistryCache is `gha-scaleset registry-cache`: the registry cache service (rfc
// GHA-006). It reads the same config as the daemon, needs no Docker access and
// no privileges: only its cache dir, its listen address and the control socket.
func runRegistryCache(res *config.Resolved, log *slog.Logger) error {
	gc := res.RegistryCache
	if !gc.Enabled {
		return errors.New("registryCache.enabled is false")
	}
	// registries served = union of every profile's runner.registries
	seen := map[string]bool{}
	var regs []string
	for _, p := range res.Profiles {
		for _, r := range p.Run.Registries {
			if n := regcache.NormRegistry(r); !seen[n] {
				seen[n] = true
				regs = append(regs, n)
			}
		}
	}
	sort.Strings(regs)
	if len(regs) == 0 {
		log.Warn("no profile routes any registry through the registry cache (runner.registries); serving nothing")
	}
	if err := os.MkdirAll(gc.Dir, 0o750); err != nil {
		return err
	}
	configured, _ := config.ParseSize(gc.Storage.Limit)
	total, free := fsSize(gc.Dir)
	dec := regcache.DecideLimit(configured, total, free)
	log.Info("registry cache "+dec.String(), "dir", gc.Dir, "cap", gc.Storage.Cap)

	store, err := regcache.OpenStore(gc.Dir, nil)
	if err != nil {
		return fmt.Errorf("open cache: %w", err)
	}
	pol := regcache.Policy{Limit: dec.Limit, HardCap: gc.Storage.Cap == "hard",
		HighWater: gc.Eviction.HighWater, LowWater: gc.Eviction.LowWater,
		Strategy: regcache.Strategy(gc.Eviction.Strategy), MaxAge: gc.Eviction.MaxAge.Duration}
	for _, x := range gc.Eviction.Exclude {
		pol.Exclude = append(pol.Exclude, regexp.MustCompile(x)) // validated at load
	}
	rules := cacheRules(gc)
	pol.Rules = rules
	if err := pol.Validate(); err != nil {
		return err
	}
	ev := regcache.NewEvictor(store, pol, nil)
	for _, w := range ruleWarnings(gc) {
		log.Warn("registry cache rule", "note", w)
	}
	byRule, pinned := ev.Usage()
	if pol.HardCap && dec.Limit > 0 && pinned > dec.Limit {
		return fmt.Errorf("pinned images already hold %s, more than the limit %s: unpin some (registryCache.rules eviction.pin / eviction.exclude) or raise storage.limit",
			regcache.HumanBytes(pinned), regcache.HumanBytes(dec.Limit))
	}
	if dec.Limit > 0 && pinned*2 > dec.Limit {
		log.Warn("pinned images hold more than half of the cache; new images may not fit", "pinned", regcache.HumanBytes(pinned), "limit", regcache.HumanBytes(dec.Limit))
	}
	log.Info("registry cache rules", "rules", len(gc.Rules), "pinned", regcache.HumanBytes(pinned), "byRule", fmt.Sprint(humanMap(byRule)))
	tags, err := regcache.OpenTags(gc.Dir, nil)
	if err != nil {
		return fmt.Errorf("open tag index: %w", err)
	}
	runners := regcache.NewRunners()
	gw := regcache.New(regcache.Options{Registries: regs, Room: ev.Room, Tags: tags, Rules: rules,
		StaleOnError: gc.StaleOnError, StaleMaxAge: gc.StaleMaxAge.Duration,
		UpstreamTimeout: gc.UpstreamTimeout.Duration, Logger: log.With("component", "registry-cache")}, runners, store)
	log.Info("registry cache serving", "listen", gc.Listen, "registries", strings.Join(regs, ","),
		"cached", store.Count(), "used", regcache.HumanBytes(store.Used()))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pub, err := net.Listen("tcp", gc.Listen)
	if err != nil {
		return fmt.Errorf("registryCache.listen: %w", err)
	}
	ctl, err := regcache.ListenUnix(gc.Control, 0o660)
	if err != nil {
		pub.Close()
		return fmt.Errorf("registryCache.control: %w", err)
	}
	// Generous write timeout: a large layer through a slow upstream takes minutes.
	pubSrv := &http.Server{Handler: regcache.Public(gw, runners), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	ctlSrv := &http.Server{Handler: regcache.Control(runners, gw, store, func() int64 { return dec.Limit }), ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- pubSrv.Serve(pub) }()
	go func() { errc <- ctlSrv.Serve(ctl) }()

	// Sweeps: every sweepInterval, and right away (at most every 10s) when
	// the hard cap refuses a write, so space frees up for the next pull.
	kick := make(chan struct{}, 1)
	store.OnFull(func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	sweep := func(why string) {
		r := ev.Sweep()
		if len(r.Digests) > 0 {
			tags.Forget(r.Digests)
		}
		byRule, pinned := ev.Usage()
		gw.Stats().RecordSweep(r, byRule, pinned)
		if r.Removed > 0 {
			log.Info("cache sweep", "trigger", why, "reason", r.Reason, "images", r.Images, "removed", r.Removed,
				"freed", regcache.HumanBytes(r.Freed), "used", regcache.HumanBytes(r.After), "limit", regcache.HumanBytes(dec.Limit))
		}
	}
	sweep("start")
	go func() {
		t := time.NewTicker(gc.Eviction.SweepInterval.Duration)
		defer t.Stop()
		var last time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				sweep("interval")
				last = time.Now()
			case <-kick:
				if time.Since(last) < 10*time.Second {
					continue
				}
				sweep("cache full")
				last = time.Now()
			}
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("registry cache server", "err", err)
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = pubSrv.Shutdown(sctx)
	_ = ctlSrv.Shutdown(sctx)
	_ = os.Remove(gc.Control)
	if err := store.SaveMeta(true); err != nil {
		log.Warn("save cache metadata", "err", err)
	}
	log.Info("registry cache stopped")
	return nil
}

// fsSize returns total and free bytes of the filesystem holding dir.
func fsSize(dir string) (total, free int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize)
}

// cacheValue returns one resolved registry cache setting for shell helpers.
func cacheValue(res *config.Resolved, key string) (string, error) {
	g := res.RegistryCache
	if rest, ok := strings.CutPrefix(key, "gateway."); ok { // helpers from < 0.6.0
		key = "registryCache." + rest
	}
	switch key {
	case "registryCache.enabled":
		return fmt.Sprint(g.Enabled), nil
	case "registryCache.dir":
		return g.Dir, nil
	case "registryCache.listen":
		return g.Listen, nil
	case "registryCache.control":
		return g.Control, nil
	case "registryCache.storage.image":
		return g.Storage.Image, nil
	case "registryCache.storage.imagePath":
		return g.ImagePath(), nil
	case "registryCache.storage.preallocate":
		return fmt.Sprint(g.Storage.Preallocate), nil
	case "registryCache.storage.limitBytes":
		n, err := config.ParseSize(g.Storage.Limit)
		return fmt.Sprint(n), err
	case "registryCache.port":
		_, port, err := net.SplitHostPort(g.Listen)
		return port, err
	}
	return "", fmt.Errorf("unknown registry cache key %q", key)
}

// prepareCacheStorage is `gha-scaleset registry-cache-storage`: the root
// ExecStartPre of the registry cache unit. Creates the cache dir and, with
// cap: hard (default), the ext4 image of exactly the limit, loop-mounted at
// the dir (grown online when the limit grew; shrinking refused). An existing
// plain-directory cache is moved into a new image. Idempotent.
func prepareCacheStorage(res *config.Resolved, log *slog.Logger, owner string) error {
	g := res.RegistryCache
	if os.Geteuid() != 0 {
		return errors.New("registry-cache-storage must run as root (systemd ExecStartPre=+)")
	}
	uid, gid, _, err := privdrop.Target(owner)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(g.Dir, 0o750); err != nil {
		return err
	}
	img := g.ImagePath()
	if img == "" {
		log.Info("registry cache storage: plain directory (no disk image)", "dir", g.Dir, "cap", g.Storage.Cap)
		return os.Chown(g.Dir, int(uid), int(gid))
	}
	limit, err := config.ParseSize(g.Storage.Limit)
	if err != nil || limit <= 0 {
		return errors.New("registryCache.storage.cap: hard needs an explicit registryCache.storage.limit (the default depends on free space and would change the image size on every start); set the limit, or storage.image: none")
	}
	sizeMB := (limit + 1<<20 - 1) >> 20
	fresh := false
	if _, err := os.Stat(img); errors.Is(err, os.ErrNotExist) {
		fresh = true
	}
	// a plain-directory cache from before: move its content into the image
	var legacy string
	if fresh && !isMountpoint(g.Dir) {
		if ents, _ := os.ReadDir(g.Dir); len(ents) > 0 {
			legacy = g.Dir + ".pre-image"
			if err := os.Rename(g.Dir, legacy); err != nil {
				return fmt.Errorf("move existing cache aside: %w", err)
			}
			if err := os.MkdirAll(g.Dir, 0o750); err != nil {
				return err
			}
		}
	}
	action, err := diskimg.Ensure(diskimg.System, diskimg.Image{File: img, Mount: g.Dir, SizeMB: sizeMB,
		Preallocate: g.Storage.Preallocate, NoExec: true})
	if err != nil {
		if legacy != "" { // put the old cache back so the service still works
			_ = os.Remove(g.Dir)
			_ = os.Rename(legacy, g.Dir)
		}
		return fmt.Errorf("registry cache image %s: %w", img, err)
	}
	// The mount must be real (and visible to us): copying into an unmounted
	// dir would silently leave the cache on the host disk.
	if !isMountpoint(g.Dir) {
		if legacy != "" {
			_ = os.Remove(g.Dir)
			_ = os.Rename(legacy, g.Dir)
		}
		return fmt.Errorf("%s is not mounted at %s after setup (running in a private mount namespace? use gha-registry-cache-storage.service, not ExecStartPre=+ of the sandboxed unit)", img, g.Dir)
	}
	if legacy != "" {
		out, err := exec.Command("cp", "-a", legacy+"/.", g.Dir+"/").CombinedOutput()
		if err != nil {
			return fmt.Errorf("copy existing cache into the image: %v: %s (old cache kept at %s)", err, strings.TrimSpace(string(out)), legacy)
		}
		if err := os.RemoveAll(legacy); err != nil {
			log.Warn("old cache dir not removed", "dir", legacy, "err", err)
		}
		log.Info("existing cache moved into the disk image", "from", legacy)
	}
	if err := chownTree(g.Dir, int(uid), int(gid)); err != nil {
		return err
	}
	if err := os.Chmod(g.Dir, 0o750); err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(g.Dir, "lost+found"))
	log.Info("registry cache storage: disk image "+action, "image", img, "dir", g.Dir, "sizeMB", sizeMB, "preallocate", g.Storage.Preallocate)
	return nil
}

// chownTree chowns the mount point and, when the cache is new or was moved
// in, everything below (cheap: only top-level dirs need it otherwise).
func chownTree(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Name() == "lost+found" && d.IsDir() {
			return filepath.SkipDir
		}
		return os.Lchown(p, uid, gid)
	})
}

func isMountpoint(dir string) bool {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	clean := filepath.Clean(dir)
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) > 4 && f[4] == clean {
			return true
		}
	}
	return false
}

// cacheRules builds per-image rules (rfc GHA-010) from config; nil without
// rules (then the plain defaults apply, as before).
func cacheRules(gc config.RegistryCacheConfig) *regcache.Rules {
	def := regcache.Settings{Rule: regcache.DefaultRule, MaxAge: gc.Eviction.MaxAge.Duration, StaleOnError: gc.StaleOnError,
		StaleMaxAge: gc.StaleMaxAge.Duration, UpstreamTimeout: gc.UpstreamTimeout.Duration, Cache: true}
	r := &regcache.Rules{Default: def}
	for i, c := range gc.Rules {
		x := regcache.Rule{Name: regcache.RuleName(i, c.Match), Match: regexp.MustCompile(c.Match), StaleOnError: c.StaleOnError}
		if c.Eviction != nil {
			x.Pin = c.Eviction.Pin
			if c.Eviction.MaxAge != nil {
				x.MaxAge = c.Eviction.MaxAge.Duration
			}
		}
		if c.StaleMaxAge != nil {
			x.StaleMaxAge = c.StaleMaxAge.Duration
		}
		if c.UpstreamTimeout != nil {
			x.UpstreamTimeout = c.UpstreamTimeout.Duration
		}
		if c.Cache != nil && !*c.Cache {
			x.NoCache = true
		}
		r.List = append(r.List, x)
	}
	return r
}

// ruleWarnings: settings that can't do what they seem to (rfc GHA-010).
func ruleWarnings(gc config.RegistryCacheConfig) []string {
	var out []string
	for i, c := range gc.Rules {
		maxAge := gc.Eviction.MaxAge.Duration
		pin := false
		if c.Eviction != nil {
			pin = c.Eviction.Pin
			if c.Eviction.MaxAge != nil {
				maxAge = c.Eviction.MaxAge.Duration
			}
		}
		stale := gc.StaleMaxAge.Duration
		if c.StaleMaxAge != nil {
			stale = c.StaleMaxAge.Duration
		}
		on := gc.StaleOnError
		if c.StaleOnError != nil {
			on = *c.StaleOnError
		}
		if on && !pin && stale > maxAge {
			out = append(out, fmt.Sprintf("rules[%d] (%s): staleMaxAge %s > maxAge %s: images are deleted after maxAge since last use, so the effective outage window is %s",
				i, c.Match, stale, maxAge, maxAge))
		}
		for j := 0; j < i; j++ {
			if gc.Rules[j].Match == c.Match {
				out = append(out, fmt.Sprintf("rules[%d] (%s) never applies: rules[%d] has the same match", i, c.Match, j))
			}
		}
	}
	return out
}

func humanMap(m map[string]int64) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = regcache.HumanBytes(v)
	}
	return out
}
