package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/privhelper"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
)

// Cloned volumes (rfc GHA-032): the root side (clonemgr) owns the pools;
// with `user:` the root parent runs it and serves the child through the
// helper, as root without `user:` the process runs it itself.

// clonesDeps are the cloned volume parts of deps.
type clonesDeps struct {
	cloneBackend func(string) (clonevol.Backend, error) // nil = the clonevol registry
	images       *clonemgr.ImageOps                     // nil = diskimg on the host
}

func (d deps) cloneOptions() clonemgr.Options {
	var st clonemgr.Stager = stage.Host{Dir: d.stages()}
	if d.stager != nil {
		if s, ok := d.stager(d.stages()).(clonemgr.Stager); ok {
			st = s
		}
	}
	return clonemgr.Options{Backend: d.cloneBackend, Stager: st, Log: d.log}
}

func (d deps) imageOps() clonemgr.ImageOps {
	if d.images != nil {
		return *d.images
	}
	return clonemgr.ImageOps{Ensure: func(im diskimg.Image) (string, error) { return diskimg.Ensure(diskimg.System, im) },
		DirectIO: diskimg.DirectIO, Mounted: stage.IsMountPoint}
}

// hasClones: some profile has a cloned volume.
func hasClones(res *config.Resolved) bool {
	for _, p := range res.Profiles {
		if len(p.Volumes.Clones()) > 0 {
			return true
		}
	}
	return false
}

// setupClones is the root phase's part for every profile: the managed
// images, then each pool's preflight (btrfs quotas enabled if not yet).
// -check: the preflight only.
func setupClones(res *config.Resolved, check bool, d deps) error {
	for _, p := range res.Profiles {
		if len(p.Volumes.Clones()) == 0 {
			continue
		}
		if !check {
			if err := clonemgr.SetupImages(p.Config, d.imageOps(), d.log); err != nil {
				return fmt.Errorf("profile %s: %w", p.ID, err)
			}
		}
		if err := clonemgr.Check(p.Config, d.cloneOptions()); err != nil {
			return fmt.Errorf("profile %s: %w", p.ID, err)
		}
	}
	return nil
}

// cloneServer is the root parent's clone manager for the helper: every
// profile's cloned volumes (nil without any).
func cloneServer(res *config.Resolved, d deps) (*clonemgr.Manager, error) {
	return clonemgr.Open(res.Profiles, d.cloneOptions())
}

// cloneDoer is how this process does cloned volumes: through the root
// parent (dropped child), itself (root: the pools' loops run until ctx
// ends), or not at all (refused); nil without cloned volumes.
func cloneDoer(ctx context.Context, res *config.Resolved, d deps) (clonemgr.Doer, error) {
	if !hasClones(res) {
		return nil, nil
	}
	if d.child() {
		c, ok := d.openHelper()
		if !ok {
			return nil, errors.New("cloned volumes: no privilege helper on fd 3")
		}
		return privhelper.CloneClient{C: c}, nil
	}
	if !d.root() {
		return nil, errors.New("cloned volumes need root (btrfs snapshots, quotas): start as root (with user: to run unprivileged)")
	}
	m, err := cloneServer(res, d)
	if err != nil {
		return nil, err
	}
	go m.Run(ctx)
	return m, nil
}

// runnerVolumes are profile p's per-runner volumes: its cloned volumes
// over do, deciding promotion with the pool's ref facts.
func runnerVolumes(p config.Profile, pool ci.Pool, do clonemgr.Doer, rec app.CloneRecorder, d deps) ([]scaler.RunnerVolume, error) {
	if len(p.Volumes.Clones()) == 0 {
		return nil, nil
	}
	if do == nil {
		return nil, errors.New("cloned volumes: no clone manager")
	}
	return app.CloneVolumes(p, do, pool, rec, d.log), nil
}

var _ app.CloneRecorder = (*metrics.Recorder)(nil)

// cloneMetrics registers segment "clonevol" (gha-scaleset): every pool's
// state on scrape, one per uri, through do (the root parent's pools when
// dropped). None without metrics.listen or cloned volumes.
func cloneMetrics(res *config.Resolved, reg *metrics.Registry, do clonemgr.Doer) {
	if do == nil || res.MetricsListen == "" {
		return
	}
	c := metrics.NewCloneCollector(reg.Options())
	pools := map[string]*metrics.CloneStats{}
	keys := map[string]string{}
	for _, p := range res.Profiles {
		for _, x := range p.Volumes.Clones() {
			cs := x.Source.Clone
			if st, ok := pools[cs.URI]; ok {
				if !slices.Contains(st.Volumes, x.Name) {
					st.Volumes = append(st.Volumes, x.Name)
				}
				continue
			}
			vl, _ := config.ParseSize(x.MaxSize)  // validated at load
			bl, _ := config.ParseSize(cs.MaxSize) // validated at load
			pools[cs.URI] = &metrics.CloneStats{Volumes: []string{x.Name}, URI: cs.URI, Backend: cs.Backend, VolumeLimit: vl, BaseLimit: bl}
			keys[cs.URI] = clonemgr.Key(p.ID, x.Name)
		}
	}
	for uri, st := range pools {
		slices.Sort(st.Volumes)
		c.Add(uri, func() metrics.CloneStats { return poolStats(*st, do, keys[uri]) })
	}
	g := prometheus.NewRegistry()
	g.MustRegister(c)
	reg.AddSegment("clonevol", g)
}

// poolStats fills base with the pool's state (unknown: sizes left out).
func poolStats(base metrics.CloneStats, do clonemgr.Doer, key string) metrics.CloneStats {
	base.ActiveBytes, base.LatestBytes = -1, -1
	s, err := do.Stats(key)
	if err != nil {
		return base
	}
	base.ActiveBytes, base.LatestBytes, base.ActiveAgeSeconds, base.Clones = s.ActiveBytes, s.LatestBytes, s.ActiveAge.Seconds(), s.Clones
	for _, l := range s.Layers {
		base.Layers = append(base.Layers, metrics.LayerStats{Layer: l.Name, Size: l.Size, Free: l.Free, Warn: l.Warn, Reserve: l.Reserve,
			Slack: l.Slack, BelowWarn: l.BelowWarn, BelowReserve: l.BelowReserve})
	}
	return base
}

// volumeRollback is -volume-rollback <volume> (root) over the selected
// profiles, each uri once (gha-scaleset volumeRollback).
func volumeRollback(res *config.Resolved, volume string, out io.Writer, d deps) error {
	if !d.root() {
		return errors.New("-volume-rollback needs root (it renames and deletes subvolumes)")
	}
	done := map[string]bool{}
	var errs []error
	for _, p := range res.Profiles {
		x, ok := p.Volumes[volume]
		if !ok || x.Source.Clone == nil || done[x.Source.Clone.URI] {
			continue
		}
		done[x.Source.Clone.URI] = true
		fmt.Fprintf(out, "profile %s: ", p.ID)
		if err := clonemgr.Rollback(p.Config, volume, d.cloneOptions(), out); err != nil {
			fmt.Fprintln(out, err)
			errs = append(errs, fmt.Errorf("profile %s: %w", p.ID, err))
		}
	}
	if len(done) == 0 {
		return fmt.Errorf("volumes.%s is not a cloned volume of the selected profiles", volume)
	}
	return errors.Join(errs...)
}
