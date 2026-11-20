package main

// Cloned volumes in the daemon (rfc GHA-032): a cloneDisk is the profile's
// scaler.RunnerDisk when volumes.docker uses source.clone. Prepare gives a
// runner a clone of the active base as its /var/lib/docker; Finished offers
// a finished runner to the pool (promotion if its job matches the rules);
// Release deletes the clone. A background loop swaps latest into active.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/ci"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/clonevol"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/metrics"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
)

// cloneDisk adapts a clonevol.Pool to scaler.RunnerDisk + scaler.Refresher.
// One per profile; profiles with the same uri share the pool.
type cloneDisk struct {
	pool *clonevol.Pool
	log  *slog.Logger
	// fallback: on a refused clone (low space) the runner gets a plain
	// directory instead, so it still starts (logged).
	fallback func(name string) (string, error)
	// refs: the profile's CI pool, for rules on refs (nil: lookups fail,
	// so such rules never promote).
	refs ci.RefFacts
	// onSkip counts a refusal for unknown facts (metrics).
	onSkip func(reason string)
}

var (
	_ scaler.RunnerDisk = (*cloneDisk)(nil)
	_ scaler.Refresher  = (*cloneDisk)(nil)
)

// Prepare: the runner's /var/lib/docker is a clone (no work dir binding).
func (c *cloneDisk) Prepare(name string) (string, string, error) {
	dir, err := c.pool.Clone(context.Background(), name)
	if errors.Is(err, clonevol.ErrLowSpace) && c.fallback != nil {
		c.log.Warn("clone pool low on space: runner gets an empty /var/lib/docker instead of a clone", "runner", name)
		dir, err = c.fallback(name)
	}
	return dir, "", err
}

// Release deletes the runner's clone (or its fallback plain dir).
func (c *cloneDisk) Release(name string) error {
	_ = os.RemoveAll(filepath.Join(diskRoot, "plain-"+name))
	return c.pool.Release(name)
}

// Finished promotes the finished runner's clone when its job matches.
func (c *cloneDisk) Finished(ctx context.Context, name string, j scaler.JobInfo) {
	f := clonevol.Facts{Repo: j.Repo, Workflow: j.Workflow, Event: j.Event, Result: j.Result, RefLookup: c.refLookup(j)}
	if ok, why := c.pool.Eligible(ctx, f); !ok {
		c.log.Debug("clone not promoted", "runner", name, "reason", why, "repo", j.Repo, "workflow", j.Workflow, "event", j.Event, "result", j.Result)
		if why == "ref_lookup" && c.onSkip != nil { // unknown facts: count it (a "rule" miss is the normal case)
			c.onSkip(why)
		}
		return
	}
	start := time.Now()
	res, err := c.pool.Promote(ctx, name)
	switch {
	case err != nil && res == "skipped":
		c.log.Warn("clone not promoted", "runner", name, "err", err)
	case err != nil:
		c.log.Error("clone promotion failed", "runner", name, "err", err, "state", cloneState(c.pool.ClonePath(name)))
	case res == "promoted":
		c.log.Info("clone staged as the next base", "runner", name, "repo", j.Repo, "workflow", j.Workflow,
			"took", time.Since(start).Round(time.Millisecond))
	default:
		c.log.Warn("clone not promoted", "runner", name, "result", res)
	}
}

// refLookup reads the job's run ref from the CI system (rfc GHA-032).
func (c *cloneDisk) refLookup(j scaler.JobInfo) func(context.Context) (string, bool, bool, error) {
	return func(ctx context.Context) (string, bool, bool, error) {
		if c.refs == nil {
			return "", false, false, errors.New("the CI driver can't report run refs")
		}
		owner, repo, _ := strings.Cut(j.Repo, "/")
		rr, err := c.refs.RunRef(ctx, owner, repo, j.WorkflowRunID)
		if err != nil {
			c.log.Warn("run ref lookup failed: clone not promoted (rules on refs never match unknown facts)",
				"repo", j.Repo, "run", j.WorkflowRunID, "err", err)
		}
		return rr.Ref, rr.Protected, rr.Fork, err
	}
}

// swapLoop makes latest active every interval until ctx ends.
func (c *cloneDisk) swapLoop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(min(every, time.Minute))
	defer t.Stop()
	for {
		if ok, err := c.pool.Swap(); err != nil {
			c.log.Error("clone base swap", "err", err)
		} else if ok {
			c.log.Info("new clone base active")
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// openPool builds the profile's pool from volumes.docker.
func openPool(be clonevol.Backend, x config.Volume, onPromotion func(string, string), onSetup func(float64)) (*clonevol.Pool, error) {
	cs := x.Source.Clone
	vol, _ := config.ParseSize(x.MaxSize)   // validated at load
	base, _ := config.ParseSize(cs.MaxSize) // validated at load
	rules := make([]clonevol.Rule, 0, len(cs.Refresh.When))
	for _, r := range cs.Refresh.When {
		rules = append(rules, r)
	}
	var del []*regexp.Regexp
	for _, p := range cs.Refresh.Prepare {
		for _, d := range p.Delete {
			re, err := regexp.Compile("^(?:" + d + ")$")
			if err != nil {
				return nil, fmt.Errorf("volumes.docker prepare %q: %w", d, err)
			}
			del = append(del, re)
		}
	}
	return clonevol.Open(be, clonevol.Options{Dir: cs.URI, MaxBase: base, MaxRunner: vol, Interval: cs.Refresh.Interval.Duration,
		Rules: rules, Delete: del, FreeReserve: freeReserve, OnPromotion: onPromotion, OnCloneSetup: onSetup})
}

// freeReserve: below this free space on the pool's filesystem no clone is
// made and nothing is promoted (rfc GHA-032: the filesystem never fills).
const freeReserve = 5 << 30

// cloneBackendOf: the clonevol registry's backend running real commands (a variable
// so tests can use the fake).
var cloneBackendOf = func(name string) (clonevol.Backend, error) { return clonevol.New(name, clonevol.System) }

// clonePoolDirs: the pool directories of every cloned volume (handed to the
// dropped user in the root phase).
func clonePoolDirs(res *config.Resolved) []string {
	var out []string
	for _, p := range res.Profiles {
		if cs := p.Config.Volumes.Clone(); cs != nil {
			out = append(out, cs.URI)
		}
	}
	return out
}

// cloneDiskOf returns the profile's cloneDisk (nil without volumes.docker
// source.clone), opening its pool once per URI (profiles may share one).
func (d *daemon) cloneDiskOf(p config.Profile, pm *metrics.Profile, log *slog.Logger, refs ci.RefFacts) (*cloneDisk, error) {
	x := p.Config.Volumes.Get(config.VolDocker)
	if x.Source.Clone == nil {
		return nil, nil
	}
	shared, err := d.sharedClone(x, pm, log)
	if err != nil {
		return nil, err
	}
	cd := *shared // this profile's view: same pool, its own CI pool for refs
	cd.refs = refs
	cd.onSkip = func(why string) { pm.ClonePromotion("skipped", why) }
	return &cd, nil
}

// sharedClone opens a uri's pool once (profiles may share it).
func (d *daemon) sharedClone(x config.Volume, pm *metrics.Profile, log *slog.Logger) (*cloneDisk, error) {
	d.clonesMu.Lock()
	defer d.clonesMu.Unlock()
	if cd, ok := d.clones[x.Source.Clone.URI]; ok {
		return cd, nil
	}
	be, err := cloneBackendOf(x.Source.Clone.Backend)
	if err != nil {
		return nil, err
	}
	pool, err := openPool(be, x, pm.ClonePromotion, pm.CloneSetup)
	if err != nil {
		return nil, fmt.Errorf("volumes.docker: %w", err)
	}
	log = log.With("component", "clonevol", "uri", x.Source.Clone.URI)
	cd := &cloneDisk{pool: pool, log: log, fallback: plainDockerDir}
	if d.clones == nil {
		d.clones = map[string]*cloneDisk{}
	}
	d.clones[x.Source.Clone.URI] = cd
	ctx := d.cloneCtx
	if ctx == nil {
		ctx = context.Background()
	}
	go cd.swapLoop(ctx, x.Source.Clone.Refresh.Interval.Duration)
	if d.cloneStats != nil {
		vol, _ := config.ParseSize(x.MaxSize)
		base, _ := config.ParseSize(x.Source.Clone.MaxSize)
		uri, backend := x.Source.Clone.URI, x.Source.Clone.Backend
		d.cloneStats.Add(uri, func() metrics.CloneStats { return cloneStatsOf(pool, uri, backend, vol, base) })
	}
	return cd, nil
}

func cloneStatsOf(p *clonevol.Pool, uri, backend string, vol, base int64) metrics.CloneStats {
	s := p.Stats()
	return metrics.CloneStats{URI: uri, Backend: backend, ActiveBytes: s.ActiveBytes, LatestBytes: s.LatestBytes,
		ActiveAgeSeconds: s.ActiveAge.Seconds(), FreeBytes: s.FreeBytes, VolumeLimit: vol, BaseLimit: base, Clones: s.Clones}
}

// plainDockerDir: a runner's empty /var/lib/docker when no clone could be
// made (low space); under the disk root, removed with the runner by Release.
func plainDockerDir(name string) (string, error) {
	dir := filepath.Join(diskRoot, "plain-"+name)
	return dir, os.MkdirAll(dir, 0o710)
}

// volumeRollback: -volume-rollback, the previous base becomes active again
// for each selected profile's cloned volume (each uri once).
func volumeRollback(res *config.Resolved, out io.Writer) int {
	code, done := 0, map[string]bool{}
	for _, p := range res.Profiles {
		x := p.Config.Volumes.Get(config.VolDocker)
		if x.Source.Clone == nil {
			fmt.Fprintf(out, "profile %s: volumes.docker is not a cloned volume\n", p.ID)
			continue
		}
		if done[x.Source.Clone.URI] {
			continue
		}
		done[x.Source.Clone.URI] = true
		be, err := cloneBackendOf(x.Source.Clone.Backend)
		var pool *clonevol.Pool
		if err == nil {
			pool, err = openPool(be, x, nil, nil)
		}
		if err == nil {
			err = pool.Rollback()
		}
		if err != nil {
			fmt.Fprintf(out, "profile %s: %v\n", p.ID, err)
			code = 1
			continue
		}
		fmt.Fprintf(out, "profile %s: previous base of %s is active again\n", p.ID, x.Source.Clone.URI)
	}
	return code
}

// checkClonePool (preflight, -check): the cloned volume's uri is a
// directory on a filesystem its backend handles, with room above the
// free-space reserve.
func checkClonePool(p config.Profile) error {
	cs := p.Config.Volumes.Clone()
	if cs == nil {
		return nil
	}
	be, err := cloneBackendOf(cs.Backend)
	if err != nil {
		return fmt.Errorf("volumes.docker.source.clone: %w", err)
	}
	hint := " (or set source.clone.image.size: the daemon then creates and mounts a btrfs image there when it starts as root)"
	if cs.Managed() {
		hint = " (source.clone.image is set: the image is mounted by the root phase; start gha-scaleset as root, with user: to drop privileges)"
	}
	if st, err := os.Stat(cs.URI); err != nil || !st.IsDir() {
		return fmt.Errorf("volumes.docker.source.clone.uri %s must be an existing directory on %s%s", cs.URI, cs.Backend, hint)
	}
	if err := be.Check(cs.URI); err != nil {
		return fmt.Errorf("volumes.docker.source.clone.uri: %w%s", err, hint)
	}
	if free, err := be.Free(cs.URI); err == nil && free < freeReserve {
		slog.Warn("cloned volume filesystem below its free-space reserve: runners get empty /var/lib/docker dirs and nothing is promoted until space is freed",
			"uri", cs.URI, "freeBytes", free, "reserveBytes", int64(freeReserve))
	}
	return nil
}

// cloneState describes a clone directory for a failure log line: owner,
// mode, and whether this process can list it.
func cloneState(dir string) string {
	st, err := os.Stat(dir)
	if err != nil {
		return "stat: " + err.Error()
	}
	s := fmt.Sprintf("mode=%v", st.Mode())
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		s += fmt.Sprintf(" owner=%d:%d", sys.Uid, sys.Gid)
	}
	if _, err := os.ReadDir(dir); err != nil {
		s += " list=" + err.Error()
	}
	return s
}

// plainRepoRE: a rule's repo pattern that is a literal owner/repo.
var plainRepoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// checkRefRules (preflight): refresh rules on refs need a driver that can
// look runs up, and its credentials need read access to runs and branches.
// Checked for every literal repo a ref rule names; rules with a repo regex
// are only reported (no repository to probe).
func checkRefRules(ctx context.Context, p config.Profile, pool ci.Pool, log *slog.Logger) error {
	cs := p.Config.Volumes.Clone()
	if cs == nil {
		return nil
	}
	rf, can := pool.(ci.RefFacts)
	for i, r := range cs.Refresh.When {
		if !r.NeedsRef() {
			continue
		}
		key := fmt.Sprintf("volumes.docker.source.clone.refresh.when[%d]", i)
		if !can {
			return fmt.Errorf("%s: driver %s can't report run refs (refs, protectedRef)", key, p.Driver)
		}
		if !plainRepoRE.MatchString(strings.ReplaceAll(r.Repo, `\.`, ".")) {
			log.Warn(key+": refs/protectedRef with a repo pattern: read access to runs and branches is only checked for literal owner/repo",
				"repo", r.Repo)
			continue
		}
		owner, repo, _ := strings.Cut(strings.ReplaceAll(r.Repo, `\.`, "."), "/")
		if err := rf.CheckRefAccess(ctx, owner, repo); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}
