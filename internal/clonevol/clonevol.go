// Package clonevol implements cloned volumes (rfc GHA-032): a pool of base
// slots on a copy-on-write filesystem, a writable clone per runner, and the
// promotion of a finished runner's clone to the next base.
//
// Layout under the pool directory (uri):
//
//	active/          read-only base runners clone (absent: empty base)
//	latest/          read-only staged base, swapped into active by Swap
//	previous/        read-only rollback slot (the active before the last swap)
//	clones/<runner>  writable clone of active, one per runner
//	stage/<runner>   working copy of a finished clone being prepared
//
// The backend (btrfs today) only provides the CoW primitives; the slot
// logic, the rules and the size gates are backend-neutral.
package clonevol

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// Backend is the copy-on-write provider (rfc GHA-032 "CloneBackend"):
// snapshot lifecycle plus size accounting, two roles.
type Backend interface {
	Snapshotter
	Accounting
}

// Snapshotter creates and removes subvolumes.
type Snapshotter interface {
	Name() string
	// Check verifies dir is on a filesystem this backend handles.
	Check(dir string) error
	// Snapshot creates dst as a snapshot of src (readOnly or writable).
	// src == "" creates an empty subvolume.
	Snapshot(src, dst string, readOnly bool) error
	// Delete removes a subvolume (read-only ones too; absent is no error).
	Delete(path string) error
}

// Accounting reads sizes and enforces the per-clone limit.
type Accounting interface {
	// Exclusive: bytes owned only by path (its growth past what it shares).
	Exclusive(path string) (int64, error)
	// Total: all bytes referenced by path.
	Total(path string) (int64, error)
	// Limit caps path's exclusive bytes (0 = remove the limit).
	Limit(path string, bytes int64) error
	// Free: bytes free on the filesystem holding dir.
	Free(dir string) (int64, error)
}

// Facts are the trusted job facts a refresh rule is evaluated on (set by
// the CI driver, never by the job).
type Facts struct {
	Repo, Workflow, Event, Result string
}

// Rule: a promotion rule; Matches decides (config.RefreshRule implements it).
type Rule interface {
	Matches(repo, workflow, event, result string) bool
}

// Options configures a Pool.
type Options struct {
	Dir          string
	MaxBase      int64 // a base never exceeds this (0 = unlimited)
	MaxRunner    int64 // per-runner limit: base + growth (0 = unlimited)
	Interval     time.Duration
	Rules        []Rule
	Delete       []*regexp.Regexp // prepare: files steps, relative to the volume
	FreeReserve  int64            // below this free space no clones/promotions (default 5%)
	Now          func() time.Time
	OnPromotion  func(result, reason string)
	OnCloneSetup func(seconds float64)
}

// Pool is one cloned volume on one host.
type Pool struct {
	o  Options
	be Backend

	mu        sync.Mutex
	lastSwap  time.Time
	activeAt  time.Time
	stagedAt  time.Time
	refreshes int
	// sizes of the read-only slots, measured once per generation (Total
	// walks the tree on btrfs): -1 = unknown.
	activeSize, latestSize, previousSize int64
}

// Slot paths.
func (p *Pool) path(parts ...string) string {
	return filepath.Join(append([]string{p.o.Dir}, parts...)...)
}

// Errors callers act on.
var (
	ErrLowSpace = errors.New("clone pool: free space below the reserve")
)

// Open checks the pool directory and creates its layout.
func Open(be Backend, o Options) (*Pool, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.OnPromotion == nil {
		o.OnPromotion = func(string, string) {}
	}
	if o.OnCloneSetup == nil {
		o.OnCloneSetup = func(float64) {}
	}
	if err := os.MkdirAll(o.Dir, 0o711); err != nil {
		return nil, err
	}
	if err := be.Check(o.Dir); err != nil {
		return nil, err
	}
	for _, d := range []string{"clones", "stage"} {
		if err := os.MkdirAll(filepath.Join(o.Dir, d), 0o711); err != nil {
			return nil, err
		}
	}
	p := &Pool{o: o, be: be, activeSize: -1, latestSize: -1, previousSize: -1}
	if st, err := os.Stat(p.path("active")); err == nil {
		p.activeAt = st.ModTime()
		p.activeSize = p.measure(p.path("active"))
	}
	if exists(p.path("latest")) {
		p.latestSize = p.measure(p.path("latest"))
	}
	return p, nil
}

// measure: a read-only slot's size (-1 = unknown).
func (p *Pool) measure(path string) int64 {
	v, err := p.be.Total(path)
	if err != nil {
		return -1
	}
	return v
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// lowSpace: free space below the reserve (default 5% of what the pool's
// filesystem holds; unknown = not low).
func (p *Pool) lowSpace() bool {
	free, err := p.be.Free(p.o.Dir)
	if err != nil {
		return false
	}
	return free < p.o.FreeReserve
}

// Clone gives runner a writable clone of the active base (an empty one when
// there is no base yet) and returns its path. With MaxRunner set, the
// clone's growth is capped at MaxRunner - base size.
func (p *Pool) Clone(ctx context.Context, runner string) (string, error) {
	dst := p.path("clones", runner)
	if exists(dst) {
		return dst, nil // adopted runner, or a retried start
	}
	if p.lowSpace() {
		return "", ErrLowSpace
	}
	start := p.o.Now()
	src := ""
	if exists(p.path("active")) {
		src = p.path("active")
	}
	if err := p.be.Snapshot(src, dst, false); err != nil {
		return "", fmt.Errorf("clone %s: %w", runner, err)
	}
	if err := p.limit(src, dst); err != nil {
		_ = p.be.Delete(dst)
		return "", err
	}
	p.o.OnCloneSetup(p.o.Now().Sub(start).Seconds())
	return dst, nil
}

// limit sets dst's growth cap: MaxRunner minus the base's size.
func (p *Pool) limit(base, dst string) error {
	if p.o.MaxRunner <= 0 {
		return nil
	}
	room := p.o.MaxRunner
	if base != "" {
		p.mu.Lock()
		sz := p.activeSize
		p.mu.Unlock()
		if sz < 0 {
			return errors.New("base size unknown")
		}
		room -= sz
	}
	if room < 1<<20 {
		room = 1 << 20 // the base alone exceeds the limit: leave a minimal margin
	}
	return p.be.Limit(dst, room)
}

// Release deletes runner's clone (after its container is confirmed gone).
func (p *Pool) Release(runner string) error {
	dst := p.path("clones", runner)
	if !exists(dst) {
		return nil
	}
	return p.be.Delete(dst)
}

// Eligible reports whether a finished job may refresh the base; reason
// explains a "no" (rule, interval).
func (p *Pool) Eligible(f Facts) (bool, string) {
	if !anyRule(p.o.Rules, f) {
		return false, "rule"
	}
	return true, ""
}

func anyRule(rs []Rule, f Facts) bool {
	for _, r := range rs {
		if r.Matches(f.Repo, f.Workflow, f.Event, f.Result) {
			return true
		}
	}
	return false
}

// Promote stages runner's finished clone as latest: snapshot it, apply the
// prepare steps, check the size, then freeze it read-only as latest. Call
// after the runner's container is confirmed gone (its data is quiescent)
// and before Release. The clone itself is left as it was.
func (p *Pool) Promote(ctx context.Context, runner string) (string, error) {
	src := p.path("clones", runner)
	if !exists(src) {
		return "failed", fmt.Errorf("promote %s: no clone", runner)
	}
	if p.lowSpace() {
		p.o.OnPromotion("skipped", "low_space")
		return "skipped", nil
	}
	work := p.path("stage", runner)
	_ = p.be.Delete(work)
	if err := p.be.Snapshot(src, work, false); err != nil {
		p.o.OnPromotion("failed", "")
		return "failed", err
	}
	defer func() { _ = p.be.Delete(work) }()
	if err := deletePaths(work, p.o.Delete); err != nil {
		p.o.OnPromotion("failed", "")
		return "failed", err
	}
	sz, err := p.be.Total(work)
	if err != nil {
		p.o.OnPromotion("failed", "")
		return "failed", err
	}
	if p.o.MaxBase > 0 && sz > p.o.MaxBase {
		p.o.OnPromotion("skipped", "too_large")
		return "skipped", fmt.Errorf("prepared clone is %d bytes, above the base limit %d: not promoted", sz, p.o.MaxBase)
	}
	return p.stage(work, sz)
}

// stage freezes work (size bytes) as the new latest (replacing an older
// staged one).
func (p *Pool) stage(work string, size int64) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := p.path("latest.new")
	_ = p.be.Delete(next)
	if err := p.be.Snapshot(work, next, true); err != nil {
		p.o.OnPromotion("failed", "")
		return "failed", err
	}
	if exists(p.path("latest")) {
		_ = p.be.Delete(p.path("latest"))
	}
	if err := os.Rename(next, p.path("latest")); err != nil {
		p.o.OnPromotion("failed", "")
		return "failed", err
	}
	p.stagedAt, p.latestSize = p.o.Now(), size
	p.refreshes++
	p.o.OnPromotion("promoted", "")
	return "promoted", nil
}

// Swap makes latest the active base if one is staged and Interval has
// passed since the last swap. Running runners keep their clones; new ones
// clone the new active. The old active becomes previous (rollback).
func (p *Pool) Swap() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !exists(p.path("latest")) {
		return false, nil
	}
	now := p.o.Now()
	if !p.lastSwap.IsZero() && now.Sub(p.lastSwap) < p.o.Interval {
		return false, nil
	}
	if exists(p.path("active")) {
		if exists(p.path("previous")) {
			if err := p.be.Delete(p.path("previous")); err != nil {
				return false, err
			}
		}
		if err := os.Rename(p.path("active"), p.path("previous")); err != nil {
			return false, err
		}
	}
	if err := os.Rename(p.path("latest"), p.path("active")); err != nil {
		return false, err
	}
	p.lastSwap, p.activeAt = now, now
	p.previousSize, p.activeSize, p.latestSize = p.activeSize, p.latestSize, -1
	return true, nil
}

// Rollback makes previous the active base again (the current active is
// discarded). Returns an error when there is no previous base.
func (p *Pool) Rollback() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !exists(p.path("previous")) {
		return errors.New("no previous base to roll back to")
	}
	if exists(p.path("active")) {
		if err := p.be.Delete(p.path("active")); err != nil {
			return err
		}
	}
	if err := os.Rename(p.path("previous"), p.path("active")); err != nil {
		return err
	}
	p.activeAt, p.activeSize, p.previousSize = p.o.Now(), p.previousSize, -1
	if p.activeSize < 0 {
		p.activeSize = p.measure(p.path("active"))
	}
	return nil
}

// deletePaths removes everything under root whose relative path matches
// one of res (directories matched are removed whole).
func deletePaths(root string, res []*regexp.Regexp) error {
	if len(res) == 0 {
		return nil
	}
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, re := range res {
			if re.MatchString(rel) {
				if err := os.RemoveAll(path); err != nil {
					return err
				}
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		return nil
	})
}

// Stats is a pool snapshot for metrics.
type Stats struct {
	ActiveBytes, LatestBytes int64
	ActiveAge                time.Duration // 0 = no active base
	FreeBytes                int64
	Clones                   map[string][2]int64 // runner -> {own, total}
}

// Stats is cheap: base sizes are the cached per-generation values; per
// clone only its own growth (exclusive bytes; total = base + own).
// Unknown values are -1 / left out, never reported as zero.
func (p *Pool) Stats() Stats {
	p.mu.Lock()
	s := Stats{ActiveBytes: p.activeSize, LatestBytes: p.latestSize, FreeBytes: -1}
	if !exists(p.path("active")) {
		s.ActiveBytes = -1
	} else if !p.activeAt.IsZero() {
		s.ActiveAge = p.o.Now().Sub(p.activeAt)
	}
	if !exists(p.path("latest")) {
		s.LatestBytes = -1
	}
	p.mu.Unlock()
	if v, err := p.be.Free(p.o.Dir); err == nil {
		s.FreeBytes = v
	}
	s.Clones = map[string][2]int64{}
	es, _ := os.ReadDir(p.path("clones"))
	for _, e := range es {
		own, err := p.be.Exclusive(p.path("clones", e.Name()))
		if err != nil {
			continue
		}
		tot := int64(-1)
		if s.ActiveBytes >= 0 {
			tot = s.ActiveBytes + own // clones made from an older base: approximate
		}
		s.Clones[e.Name()] = [2]int64{own, tot}
	}
	return s
}

// ClonePath is where runner's clone lives (it may not exist).
func (p *Pool) ClonePath(runner string) string { return p.path("clones", runner) }
