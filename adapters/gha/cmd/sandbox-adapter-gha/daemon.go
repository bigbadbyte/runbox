package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/configuration"
	"github.com/bigbadbyte/runbox/adapters/ci/diskimg"
	"github.com/bigbadbyte/runbox/adapters/ci/metrics"
)

// runParts are what run built before the profiles start.
type runParts struct {
	pools []ci.Pool
	adm   *app.Admission
	svc   *app.Services
	f     *cliFlags
	args  []string
}

// serve runs the profiles under the supervisor, the host services, the
// metrics endpoint and the config reload until ctx ends. A restart-class
// reload stops everything gracefully and returns exitCode(restartCode).
func serve(ctx context.Context, res *config.Resolved, b built, rp runParts, d deps) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reg := metrics.NewRegistry(version, metrics.Options{Exemplars: res.Metrics.Exemplars, NativeHistograms: res.Metrics.NativeHistograms,
		RunLabels: res.Metrics.RunLabels, Namespace: cmpOr(metricNS, prof.MetricNS), AlsoNamespace: alsoNS(res.Metrics.LegacyNames)})
	reg.SetGlobalMax(res.GlobalMax)
	serviceMetrics(res, reg)
	sh := shared{adm: rp.adm, svc: rp.svc, hub: b.hub, backends: b.backends, reg: reg, killBusy: *rp.f.killBusy}
	sh.res = newResMetrics(res, reg, b.eng, resHostFor(d), d)
	go sh.res.loop(ctx)
	if ii, ok := b.eng.(app.ImageInspector); ok {
		sh.images = ii
	}
	var err error
	if sh.clones, err = cloneDoer(ctx, res, d); err != nil {
		return err
	}
	cloneMetrics(res, reg, sh.clones)
	runs, err := newScalers(ctx, res, rp.pools, sh, d)
	if err != nil {
		return err
	}
	sup := newSupervisor(ctx, sh, b, d)
	for _, pr := range runs {
		sup.launch(pr)
	}
	rp.svc.FirewallOK = reg.SetDNSFirewallOK
	rp.svc.Start(ctx, sup.cacheTokens, b.hub)
	if err := serveMetrics(ctx, res.Profiles[0].Metrics.Listen, reg, d.log); err != nil {
		cancel()
		_ = sup.wait()
		return err
	}
	restart := false
	rl := startReload(ctx, res, reloadSpec{cfgPath: *rp.f.path, args: rp.args, obs: reg}, d)
	restartOnRootKeys(rl, func() { restart = true; cancel() }, d.log)
	sup.subscribe(rl)
	wireLive(rl, d)
	err = sup.wait()
	if restart {
		d.log.Info("restarting for a config change (busy runners keep running and are adopted)")
		return errors.Join(err, exitCode(restartCode))
	}
	return err
}

// wireLive: the daemon-wide live keys: logLevel and the cloned volumes'
// image sizes.
func wireLive(rl *reloader, d deps) {
	rl.effective.OnChange([]string{"logLevel"}, func(configuration.Change) {
		if d.level != nil {
			_ = d.level.UnmarshalText([]byte(rl.current().LogLevel))
		}
	})
	rl.effective.OnChange([]string{"profiles"}, func(c configuration.Change) {
		if changedImageSize(c.Keys) {
			growCloneImages(rl.current(), d.growImage(), d.log)
		}
	})
}

// growImage is diskimg.Grow on the host (d.grow in tests).
func (d deps) growImage() func(diskimg.Image) (string, error) {
	if d.grow != nil {
		return d.grow
	}
	return func(im diskimg.Image) (string, error) { return diskimg.Grow(diskimg.System, im) }
}

// growCloneImages (config reload, class live): a raised image.size grows
// the mounted image online. Shrinking is refused and logged; the image
// keeps its size. New or moved images need the root phase (restart).
func growCloneImages(res *config.Resolved, grow func(diskimg.Image) (string, error), log *slog.Logger) {
	seen := map[string]bool{}
	for _, p := range res.Profiles {
		ims, err := clonemgr.Images(p.Config)
		if err != nil {
			log.Error("cloned volume image: grow", "profile", p.ID, "err", err)
			continue
		}
		for _, im := range ims {
			if seen[im.File] {
				continue
			}
			seen[im.File] = true
			action, err := grow(im)
			switch {
			case err != nil:
				log.Error("cloned volume image: not grown; it keeps its size", "image", im.File, "sizeMB", im.SizeMB, "err", err)
			case action == "grown":
				log.Info("cloned volume image grown online", "image", im.File, "uri", im.Mount, "sizeMB", im.SizeMB)
			}
		}
	}
}

// startLogger: the daemon's logger at a level a reload may change.
func startLogger(w io.Writer, res *config.Resolved, d *deps) {
	if d.log != nil {
		return
	}
	d.level = new(slog.LevelVar)
	_ = d.level.UnmarshalText([]byte(res.LogLevel))
	d.log = levelLogger(w, d.level, res.LogFormat)
}

// bootstrapFetch (gha-scaleset rfc GHA-029 phase 1): with config.src, fetch
// the document into -config before it is read. Not in the dropped child
// (the root parent fetched) nor for -version/-print-schema.
func bootstrapFetch(ctx context.Context, args []string, d deps) error {
	if d.child() {
		return nil
	}
	fs, f := newFlagSet(io.Discard)
	cs, cfgPath, skip := sourceArgs(fs, f, args, d.env)
	if skip || cs.Src.Type == "" {
		return nil
	}
	if err := fetchAtStart(ctx, cs, cfgPath, newLogger(d.stdout, "info", "text")); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}
