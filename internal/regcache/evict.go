package regcache

import (
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"
)

// Strategy picks eviction order.
type Strategy string

const (
	EvictLRU    Strategy = "lru"    // least recently used first
	EvictOldest Strategy = "oldest" // first stored first
	EvictTTL    Strategy = "ttl"    // only objects older than MaxAge, oldest first
)

// Policy configures the cap and sweeper (rfc GHA-006 §5).
type Policy struct {
	Limit     int64 // bytes; 0 = unlimited
	HardCap   bool  // refuse to store beyond Limit (Room); soft = sweeper only
	HighWater int   // percent of Limit that triggers a sweep (default 90)
	LowWater  int   // percent to sweep down to (default 80)
	Strategy  Strategy
	MaxAge    time.Duration    // ttl strategy and unreferenced-blob GC (default 720h)
	Exclude   []*regexp.Regexp // registry/repo patterns never evicted
}

// Validate checks a policy and fills defaults.
func (p *Policy) Validate() error {
	if p.HighWater == 0 {
		p.HighWater = 90
	}
	if p.LowWater == 0 {
		p.LowWater = 80
	}
	if p.Strategy == "" {
		p.Strategy = EvictLRU
	}
	if p.MaxAge == 0 {
		p.MaxAge = 720 * time.Hour
	}
	switch p.Strategy {
	case EvictLRU, EvictOldest, EvictTTL:
	default:
		return fmt.Errorf("eviction strategy %q: want lru, oldest or ttl", p.Strategy)
	}
	if p.LowWater <= 0 || p.HighWater > 100 || p.LowWater >= p.HighWater {
		return fmt.Errorf("eviction water marks: need 0 < lowWater (%d) < highWater (%d) <= 100", p.LowWater, p.HighWater)
	}
	if p.Limit < 0 {
		return fmt.Errorf("storage limit must be >= 0")
	}
	return nil
}

// Evictor enforces a Policy on a Store.
type Evictor struct {
	s   *Store
	p   Policy
	now func() time.Time
	mu  sync.Mutex // one sweep at a time
}

// NewEvictor returns an evictor; p must be validated.
func NewEvictor(s *Store, p Policy, now func() time.Time) *Evictor {
	if now == nil {
		now = time.Now
	}
	if p.HardCap && p.Limit > 0 {
		s.SetLimit(p.Limit)
	}
	return &Evictor{s: s, p: p, now: now}
}

// NewEvictor also installs the hard cap on the store (exact: committed +
// in-flight bytes, enforced per written chunk).

// Room implements Options.Room: quick pre-check before starting an object
// (the store's reservation is the exact enforcement).
func (e *Evictor) Room(n int64) bool {
	if !e.p.HardCap || e.p.Limit <= 0 {
		return true
	}
	u, r := e.s.Usage()
	return u+r+n <= e.p.Limit
}

// SweepResult reports one sweep.
type SweepResult struct {
	Before, After int64
	Removed       int
	Freed         int64
	Reason        string
	Digests       map[string]bool // removed digests (to forget tag/public state)
}

func (e *Evictor) excluded(c Candidate) bool {
	for _, re := range e.p.Exclude {
		for _, r := range c.Repos {
			if re.MatchString(r) {
				return true
			}
		}
	}
	return false
}

// Sweep evicts according to the policy. Objects being read and excluded
// repositories are never removed.
func (e *Evictor) Sweep() SweepResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	res := SweepResult{Before: e.s.Used()}
	cands := e.s.Snapshot()
	now := e.now()
	var victims []Candidate
	switch {
	case e.p.Strategy == EvictTTL:
		for _, c := range cands {
			if now.Sub(c.Stored) > e.p.MaxAge && !e.excluded(c) {
				victims = append(victims, c)
			}
		}
		sort.Slice(victims, func(i, j int) bool { return victims[i].Stored.Before(victims[j].Stored) })
		res.Reason = "ttl"
	case e.p.Limit > 0 && res.Before*100 > e.p.Limit*int64(e.p.HighWater):
		target := e.p.Limit * int64(e.p.LowWater) / 100
		ordered := make([]Candidate, 0, len(cands))
		for _, c := range cands {
			if !e.excluded(c) {
				ordered = append(ordered, c)
			}
		}
		if e.p.Strategy == EvictOldest {
			sort.Slice(ordered, func(i, j int) bool { return ordered[i].Stored.Before(ordered[j].Stored) })
		} else {
			sort.Slice(ordered, func(i, j int) bool { return ordered[i].LastUsed.Before(ordered[j].LastUsed) })
		}
		used := res.Before
		for _, c := range ordered {
			if used <= target {
				break
			}
			victims = append(victims, c)
			used -= c.Size
		}
		res.Reason = fmt.Sprintf("above high water (%d%%), %s", e.p.HighWater, e.p.Strategy)
	}
	// Unreferenced old blobs go too (no cached manifest names them).
	if len(victims) == 0 {
		victims = e.unreferenced(cands, now)
		if len(victims) > 0 {
			res.Reason = "unreferenced"
		}
	}
	for _, v := range victims {
		if n := e.s.Remove(v.Digest); n > 0 {
			res.Removed++
			res.Freed += n
			if res.Digests == nil {
				res.Digests = map[string]bool{}
			}
			res.Digests[v.Digest] = true
		}
	}
	res.After = e.s.Used()
	return res
}

// unreferenced returns blobs older than MaxAge that no cached manifest lists.
func (e *Evictor) unreferenced(cands []Candidate, now time.Time) []Candidate {
	ref := map[string]bool{}
	for _, c := range cands {
		if !c.Manifest {
			continue
		}
		if body, _, ok := e.s.Manifest(c.Digest, ""); ok {
			for _, d := range children(body) {
				ref[d] = true
			}
		}
	}
	var out []Candidate
	for _, c := range cands {
		if !c.Manifest && !ref[c.Digest] && now.Sub(c.LastUsed) > e.p.MaxAge && !e.excluded(c) {
			out = append(out, c)
		}
	}
	return out
}
