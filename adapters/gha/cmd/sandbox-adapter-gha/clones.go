package main

import (
	"context"
	"errors"
	"io"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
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

// setupClones is the root phase's part: the managed images, then each
// pool's preflight (btrfs quotas enabled if not yet). -check: the
// preflight only.
func setupClones(cfg *config.Config, check bool, d deps) error {
	if len(cfg.Volumes.Clones()) == 0 {
		return nil
	}
	if !check {
		if err := clonemgr.SetupImages(cfg, d.imageOps(), d.log); err != nil {
			return err
		}
	}
	return clonemgr.Check(cfg, d.cloneOptions())
}

// cloneServer is the root parent's clone manager for the helper (nil
// without cloned volumes).
func cloneServer(cfg *config.Config, d deps) (*clonemgr.Manager, error) {
	return clonemgr.Open(cfg, d.cloneOptions())
}

// cloneDoer is how this process does cloned volumes: through the root
// parent (dropped child), itself (root: the pools' loops run until ctx
// ends), or not at all (refused); nil without cloned volumes.
func cloneDoer(ctx context.Context, cfg *config.Config, d deps) (clonemgr.Doer, error) {
	if len(cfg.Volumes.Clones()) == 0 {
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
	m, err := cloneServer(cfg, d)
	if err != nil {
		return nil, err
	}
	go m.Run(ctx)
	return m, nil
}

// runnerVolumes are the scaler's per-runner volumes: the cloned volumes,
// deciding promotion with the pool's ref facts.
func runnerVolumes(ctx context.Context, cfg *config.Config, pool ci.Pool, d deps) ([]scaler.RunnerVolume, error) {
	do, err := cloneDoer(ctx, cfg, d)
	if err != nil || do == nil {
		return nil, err
	}
	return app.CloneVolumes(cfg, do, pool, nil, d.log), nil
}

// volumeRollback is -volume-rollback <volume> (root).
func volumeRollback(cfg *config.Config, volume string, out io.Writer, d deps) error {
	if !d.root() {
		return errors.New("-volume-rollback needs root (it renames and deletes subvolumes)")
	}
	return clonemgr.Rollback(cfg, volume, d.cloneOptions(), out)
}
