package clonemgr

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
)

// pool is one uri's pool, its free-space layers and alarm.
type pool struct {
	pool  *clonevol.Pool
	space *clonevol.Space
	every time.Duration // refresh.interval: how often latest may become active
	alarm *spaceAlarm
	log   *slog.Logger
}

func openShared(x config.Volume, o Options) (*pool, error) {
	cs := x.Source.Clone
	be, err := o.backend(cs.Backend)
	if err != nil {
		return nil, err
	}
	space, err := spaceOf(be, cs)
	if err != nil {
		return nil, fmt.Errorf("source.clone.space: %w", err)
	}
	p, err := openPool(be, x, space)
	if err != nil {
		return nil, err
	}
	log := o.Log.With("component", "clonevol", "uri", cs.URI)
	return &pool{pool: p, space: space, every: cs.Refresh.Interval.Duration, alarm: &spaceAlarm{log: log}, log: log}, nil
}

// spaceOf: the pool's free-space layers (its file system, plus the host
// file system for a sparse managed image) and policy.
func spaceOf(be clonevol.Backend, cs *config.CloneSource) (*clonevol.Space, error) {
	pol, err := cs.Space.Policy()
	if err != nil {
		return nil, err
	}
	layers := []clonevol.Layer{clonevol.PoolLayer(be, cs.URI)}
	if cs.Managed() && !cs.Image.Preallocate {
		layers = append(layers, clonevol.HostLayer(cs.ImageFile()))
	}
	return clonevol.NewSpace(pol, layers...), nil
}

// openPool builds a pool from a cloned volume (space nil: the default).
func openPool(be clonevol.Backend, x config.Volume, space *clonevol.Space) (*clonevol.Pool, error) {
	cs := x.Source.Clone
	vol, _ := config.ParseSize(x.MaxSize)   // validated at load
	base, _ := config.ParseSize(cs.MaxSize) // validated at load
	steps := make([]clonevol.Step, 0, len(cs.Refresh.Prepare))
	for i, ps := range cs.Refresh.Prepare {
		st, err := clonevol.NewStep(ps.Spec())
		if err != nil {
			return nil, fmt.Errorf("prepare[%d]: %w", i, err)
		}
		steps = append(steps, st)
	}
	return clonevol.Open(be, clonevol.Options{Dir: cs.URI, MaxBase: base, MaxRunner: vol, Interval: cs.Refresh.Interval.Duration,
		Rules: Rules(cs), Prepare: steps, Space: space})
}

// Rules are a cloned volume's refresh rules.
func Rules(cs *config.CloneSource) []clonevol.Rule {
	rules := make([]clonevol.Rule, 0, len(cs.Refresh.When))
	for _, r := range cs.Refresh.When {
		rules = append(rules, r)
	}
	return rules
}

// SpaceEvery is how often free space is re-checked (a variable for tests).
var SpaceEvery = 10 * time.Second

// loop swaps latest into active (checked every minute at most, the pool
// keeps the interval) and re-checks free space until ctx ends.
func (p *pool) loop(ctx context.Context) {
	swap := time.NewTicker(min(p.every, time.Minute))
	defer swap.Stop()
	space := time.NewTicker(SpaceEvery)
	defer space.Stop()
	p.checkSpace()
	for {
		select {
		case <-ctx.Done():
			return
		case <-swap.C:
			p.swap()
		case <-space.C:
			p.checkSpace()
		}
	}
}

func (p *pool) swap() {
	if ok, err := p.pool.Swap(); err != nil {
		p.log.Error("clone base swap", "err", err)
	} else if ok {
		p.log.Info("new clone base active")
	}
}

func (p *pool) checkSpace() { p.alarm.observe(p.space.Check()) }

// clone makes runner's clone; secs is how long it took (< 0: it existed).
func (p *pool) clone(runner string) (float64, string, error) {
	_, err := os.Lstat(p.pool.ClonePath(runner))
	made := errors.Is(err, fs.ErrNotExist)
	start := time.Now()
	dir, err := p.pool.Clone(context.Background(), runner)
	if err != nil || !made {
		return -1, dir, err
	}
	return time.Since(start).Seconds(), dir, nil
}

// stats: the pool's sizes and clones, and every layer's free space
// (unknown sizes -1).
func (p *pool) stats() Stats {
	out := Stats{Stats: p.pool.Stats()}
	for _, st := range p.space.Check() {
		l := Layer{Name: st.Layer, Size: st.Size, Free: st.Free, Warn: st.T.Warn, Reserve: st.T.Reserve, Slack: st.T.Slack,
			BelowWarn: st.Warn, BelowReserve: st.Short}
		if st.Err != nil && st.Size == 0 {
			l.Size, l.Free = -1, -1
		}
		out.Layers = append(out.Layers, l)
	}
	return out
}

// spaceAlarm logs a layer's transitions (warn, short, recovered) once each.
type spaceAlarm struct {
	log  *slog.Logger
	mu   sync.Mutex
	last map[string]string
}

func layerState(st clonevol.SpaceState, last string) string {
	switch {
	case st.Err != nil:
		return last // unknown: no transition
	case st.Short:
		return "short"
	case st.Warn:
		return "warn"
	}
	return "ok"
}

func (a *spaceAlarm) observe(states []clonevol.SpaceState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.last == nil {
		a.last = map[string]string{}
	}
	for _, st := range states {
		now := layerState(st, a.last[st.Layer])
		if now == a.last[st.Layer] {
			continue
		}
		args := []any{"layer", st.Layer, "freeBytes", st.Free, "sizeBytes", st.Size, "warnBytes", st.T.Warn,
			"reserveBytes", st.T.Reserve, "resumeBytes", st.T.Resume, "slackBytes", st.T.Slack}
		switch now {
		case "short":
			a.log.Error("cloned volume storage below its free-space reserve: new runners using it wait (jobs stay queued), nothing is promoted", args...)
		case "warn":
			a.log.Warn("cloned volume storage low on free space", args...)
		default:
			if a.last[st.Layer] != "" {
				a.log.Info("cloned volume storage has room again", args...)
			}
		}
		a.last[st.Layer] = now
	}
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
