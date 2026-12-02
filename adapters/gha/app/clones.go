package app

// Cloned volumes on the unprivileged side (rfc GHA-032, gha-scaleset
// cmd/gha-scaleset/clonedisk.go): a CloneVolume is a scaler RunnerVolume
// for one volume with source.clone. The root side (clonemgr, through the
// helper when dropped) makes, stages, promotes and removes the clones;
// this side decides which finished runners may become the next base, from
// the refresh rules and the run's ref facts read from GitHub.

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

// CloneRecorder counts promotion outcomes and times clone setup
// (gha-scaleset volume_refresh_total{volume,result,reason},
// volume_clone_seconds{volume}); nil = none.
type CloneRecorder interface {
	ClonePromotion(volume, result, reason string)
	CloneSetup(volume string, seconds float64)
}

// CloneVolume is one cloned volume of the scale set.
type CloneVolume struct {
	name  string // volumes.<name>
	key   string // the doer's name for it (clonemgr.Key)
	rules []clonevol.Rule
	do    clonemgr.Doer
	refs  ci.RefFacts // nil: rules on refs never match
	rec   CloneRecorder
	log   *slog.Logger
}

var (
	_ scaler.RunnerVolume = (*CloneVolume)(nil)
	_ scaler.Refresher    = (*CloneVolume)(nil)
	_ scaler.Gate         = (*CloneVolume)(nil)
	_ scaler.Lister       = (*CloneVolume)(nil)
)

// CloneVolumes are profile p's cloned volumes over do; refs is the CI
// pool if it can report run refs (any other value: it can't).
func CloneVolumes(p config.Profile, do clonemgr.Doer, refs any, rec CloneRecorder, log *slog.Logger) []scaler.RunnerVolume {
	rf, _ := refs.(ci.RefFacts)
	var out []scaler.RunnerVolume
	for _, x := range p.Volumes.Clones() {
		out = append(out, &CloneVolume{name: x.Name, key: clonemgr.Key(p.ID, x.Name), rules: clonemgr.Rules(x.Source.Clone), do: do, refs: rf, rec: rec,
			log: log.With("volume", x.Name)})
	}
	return out
}

// Name implements scaler.RunnerVolume.
func (c *CloneVolume) Name() string { return c.name }

// Prepare implements scaler.RunnerVolume.
func (c *CloneVolume) Prepare(runner string) error {
	secs, err := c.do.Prepare(c.key, runner)
	if err == nil && secs >= 0 && c.rec != nil {
		c.rec.CloneSetup(c.name, secs)
	}
	return err
}

// Release implements scaler.RunnerVolume.
func (c *CloneVolume) Release(runner string) error { return c.do.Release(c.key, runner) }

// Runners implements scaler.Lister.
func (c *CloneVolume) Runners() ([]string, error) { return c.do.Runners(c.key) }

// Open implements scaler.Gate; an unknown state keeps it open (the root
// side refuses the clone itself when space is short).
func (c *CloneVolume) Open() (bool, string) {
	open, why, err := c.do.Open(c.key)
	if err != nil {
		c.log.Warn("cloned volume gate", "err", err)
		return true, ""
	}
	return open, why
}

// Finished implements scaler.Refresher: promote the runner's clone when
// its job matches the rules.
func (c *CloneVolume) Finished(ctx context.Context, runner string, j scaler.JobInfo) {
	f := clonevol.Facts{Repo: j.Repo, Workflow: j.Workflow, Event: j.Event, Result: j.Result, RefLookup: c.refLookup(j)}
	if ok, why := clonevol.Eligible(ctx, c.rules, f); !ok {
		c.log.Debug("clone not promoted", "runner", runner, "reason", why, "repo", j.Repo, "workflow", j.Workflow, "event", j.Event, "result", j.Result)
		if why == "ref_lookup" { // unknown facts: count it (a "rule" miss is the normal case)
			c.count("skipped", why)
		}
		return
	}
	res, err := c.do.Promote(c.key, runner)
	switch {
	case err != nil && res.Result == "skipped":
		c.log.Warn("clone not promoted", "runner", runner, "err", err)
	case err != nil:
		c.log.Error("clone promotion failed", "runner", runner, "err", err)
	case res.Result == "promoted":
		c.log.Info("clone staged as the next base", "runner", runner, "repo", j.Repo, "workflow", j.Workflow)
	default:
		c.log.Warn("clone not promoted", "runner", runner, "result", res.Result, "reason", res.Reason)
	}
	c.count(res.Result, res.Reason)
}

func (c *CloneVolume) count(result, reason string) {
	if c.rec != nil {
		c.rec.ClonePromotion(c.name, result, reason)
	}
}

// refLookup reads the job's run ref from the CI system.
func (c *CloneVolume) refLookup(j scaler.JobInfo) func(context.Context) (string, bool, bool, error) {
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

// cloneMounts are a runner's cloned volume binds: its clone (or the
// staging mount of it) at each volume's mountPath.
func cloneMounts(vs []clonemgr.Volume, stageDir, runner string) []sandbox.Mount {
	out := make([]sandbox.Mount, 0, len(vs))
	for _, v := range vs {
		out = append(out, sandbox.Mount{Source: v.Source(stageDir, runner), Target: v.MountPath, ReadOnly: v.Flags.ReadOnly})
	}
	return out
}
