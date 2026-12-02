// Package clonemgr runs cloned volumes (rfc GHA-032, gha-scaleset
// cmd/gha-scaleset/clone{pool,disk}.go) on the root side. The adapter keeps
// no capability after dropping privileges, so every snapshot, delete,
// quota, chown and staging mount happens here, in the root parent (or the
// process itself when it runs as root without `user:`). The unprivileged
// side decides (refresh rules, the run's ref from GitHub) and asks through
// the Doer interface; privhelper carries the calls.
//
// One pool per uri, shared by every volume naming it; its loop swaps latest
// into active and re-checks free space, and the space alarm logs layer
// transitions.
package clonemgr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
)

// Doer is what the unprivileged side may ask for a configured volume and
// one of its runners.
type Doer interface {
	// Prepare gives runner a clone of the volume's active base, staged
	// with its flags at Volume.Source; seconds is how long making the
	// clone took (< 0: it existed already).
	Prepare(volume, runner string) (seconds float64, err error)
	// Release removes the runner's staging mount and clone.
	Release(volume, runner string) error
	// Promote stages the finished runner's clone as the next base (the
	// caller decided it is eligible).
	Promote(volume, runner string) (Promotion, error)
	// Runners lists the runners with a clone in the volume's pool.
	Runners(volume string) ([]string, error)
	// Open is the volume's gate: closed (with a reason) while its storage
	// is below the free-space reserve.
	Open(volume string) (bool, string, error)
	// Stats is the state of the volume's pool (metrics).
	Stats(volume string) (Stats, error)
}

// Promotion is a promotion's outcome: Result promoted, skipped or failed;
// Reason for a skip: too_large (above source.clone.maxSize) or low_space
// (below the free-space reserve).
type Promotion struct{ Result, Reason string }

// Stats is a pool's state: its sizes and clones, and its free-space layers.
type Stats struct {
	clonevol.Stats
	Layers []Layer
}

// Layer is one file system the pool can fill; Size and Free < 0: unknown.
type Layer struct {
	Name                    string
	Size, Free              int64
	Warn, Reserve, Slack    int64
	BelowWarn, BelowReserve bool
}

// Volume is one cloned volume as both sides see it.
type Volume struct {
	Name      string // Key(profile, volume name): unique across profiles
	URI       string // the pool directory
	MountPath string // where runners see it
	Flags     stage.Flags
}

// Key names profile id's volume across profiles: the plain name for the
// root profile, "<id>.<name>" for an aux one (volume and profile names
// have no dots).
func Key(id, name string) string {
	if id == config.DefaultProfile {
		return name
	}
	return id + "." + name
}

// Volumes are profile id's cloned volumes (config c), sorted by name.
func Volumes(id string, c *config.Config) ([]Volume, error) {
	var out []Volume
	for _, x := range c.Volumes.Clones() {
		mo, err := x.Mount(true)
		if err != nil {
			return nil, fmt.Errorf("volumes.%s: %w", x.Name, err)
		}
		out = append(out, Volume{Name: Key(id, x.Name), URI: x.Source.Clone.URI, MountPath: x.MountPath,
			Flags: stage.Flags{ReadOnly: mo.ReadOnly, NoExec: mo.NoExec, NoSuid: mo.NoSuid, NoDev: mo.NoDev}})
	}
	return out, nil
}

// Names are the volumes' names.
func Names(vs []Volume) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.Name
	}
	return out
}

// Staged: the volume's flags need a staging mount (Docker's bind mount
// can only add ro).
func (v Volume) Staged() bool { return v.Flags.NoExec || v.Flags.NoSuid || v.Flags.NoDev }

// stageKey: the runner's staging bind of this volume.
func (v Volume) stageKey(runner string) string { return "clone-" + v.Name + "-" + runner }

// Source is what a runner's sandbox binds: its clone, or the staging mount
// of it under stageDir. Both sides derive it from the names alone.
func (v Volume) Source(stageDir, runner string) string {
	src := clonevol.ClonePath(v.URI, runner)
	if !v.Staged() {
		return src
	}
	return stage.Path(stageDir, v.stageKey(runner), src, v.Flags)
}

// Stager makes and removes staging mounts (stage.Host on the root side).
type Stager interface {
	stage.Stager
	Unstage(key string) error
}

// Options are the outside world of a Manager.
type Options struct {
	// Backend builds a clone backend by name (nil = the clonevol registry
	// running real commands).
	Backend func(name string) (clonevol.Backend, error)
	Stager  Stager
	Log     *slog.Logger
}

func (o Options) backend(name string) (clonevol.Backend, error) {
	if o.Backend != nil {
		return o.Backend(name)
	}
	return clonevol.New(name, clonevol.System)
}

// Manager owns the pools of one config's cloned volumes.
type Manager struct {
	vols  map[string]*managed
	pools map[string]*pool // by uri
	st    Stager
	log   *slog.Logger
}

type managed struct {
	Volume
	pool *pool
}

// Open opens every profile's cloned volumes, each uri's pool once (volumes
// of any profile naming it share it, as in gha-scaleset). Nil without any.
func Open(ps []config.Profile, o Options) (*Manager, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	m := &Manager{vols: map[string]*managed{}, pools: map[string]*pool{}, st: o.Stager, log: o.Log}
	for _, p := range ps {
		if err := m.add(p, o); err != nil {
			return nil, err
		}
	}
	if len(m.vols) == 0 {
		return nil, nil
	}
	return m, nil
}

func (m *Manager) add(p config.Profile, o Options) error {
	vs, err := Volumes(p.ID, p.Config)
	if err != nil {
		return err
	}
	for _, v := range vs {
		x := p.Volumes[strings.TrimPrefix(v.Name, p.ID+".")]
		pl, ok := m.pools[v.URI]
		if !ok {
			if pl, err = openShared(x, o); err != nil {
				return fmt.Errorf("volumes.%s: %w", v.Name, err)
			}
			m.pools[v.URI] = pl
		}
		m.vols[v.Name] = &managed{Volume: v, pool: pl}
	}
	return nil
}

// Volumes are the managed volumes, sorted by name.
func (m *Manager) Volumes() []Volume {
	out := make([]Volume, 0, len(m.vols))
	for _, v := range m.vols {
		out = append(out, v.Volume)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Run keeps every pool's loop going until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	done := make(chan struct{}, len(m.pools))
	for _, p := range m.pools {
		go func() { p.loop(ctx); done <- struct{}{} }()
	}
	for range m.pools {
		<-done
	}
}

func (m *Manager) vol(name string) (*managed, error) {
	v, ok := m.vols[name]
	if !ok {
		return nil, fmt.Errorf("volumes.%s is not a cloned volume", name)
	}
	return v, nil
}

var _ Doer = (*Manager)(nil)

// Prepare implements Doer.
func (m *Manager) Prepare(volume, runner string) (float64, error) {
	v, err := m.vol(volume)
	if err != nil {
		return -1, err
	}
	secs, dir, err := v.pool.clone(runner)
	if err != nil {
		return -1, err
	}
	if !v.Staged() {
		return secs, nil
	}
	if _, err := m.st.Stage(v.stageKey(runner), dir, v.Flags); err != nil {
		_ = v.pool.pool.Release(runner)
		return -1, err
	}
	return secs, nil
}

// Release implements Doer.
func (m *Manager) Release(volume, runner string) error {
	v, err := m.vol(volume)
	if err != nil {
		return err
	}
	if v.Staged() {
		if err := m.st.Unstage(v.stageKey(runner)); err != nil {
			m.log.Warn("remove the clone's staging mount", "volume", volume, "runner", runner, "err", err)
		}
	}
	return v.pool.pool.Release(runner)
}

// Promote implements Doer.
func (m *Manager) Promote(volume, runner string) (Promotion, error) {
	v, err := m.vol(volume)
	if err != nil {
		return Promotion{Result: "failed"}, err
	}
	start := time.Now()
	res, err := v.pool.pool.Promote(context.Background(), runner)
	switch {
	case err != nil && res != "skipped":
		m.log.Error("clone promotion failed", "volume", volume, "runner", runner, "err", err,
			"state", cloneState(v.pool.pool.ClonePath(runner)))
	case res == "promoted":
		m.log.Info("clone staged as the next base", "volume", volume, "runner", runner, "took", time.Since(start).Round(time.Millisecond))
	}
	return Promotion{Result: res, Reason: skipReason(res, err)}, err
}

// skipReason: why Pool.Promote skipped (its skips are the base limit and
// free space).
func skipReason(res string, err error) string {
	switch {
	case res != "skipped":
		return ""
	case errors.Is(err, clonevol.ErrTooLarge):
		return "too_large"
	}
	return "low_space"
}

// Stats implements Doer.
func (m *Manager) Stats(volume string) (Stats, error) {
	v, err := m.vol(volume)
	if err != nil {
		return Stats{}, err
	}
	return v.pool.stats(), nil
}

// Runners implements Doer.
func (m *Manager) Runners(volume string) ([]string, error) {
	v, err := m.vol(volume)
	if err != nil {
		return nil, err
	}
	return v.pool.pool.Runners()
}

// Open implements Doer.
func (m *Manager) Open(volume string) (bool, string, error) {
	v, err := m.vol(volume)
	if err != nil {
		return false, "", err
	}
	if short, _ := v.pool.space.Short(); short {
		return false, "space", nil
	}
	return true, "", nil
}
