package regcache

import (
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"
)

// Strategy orders evictions when the cache is above highWater.
type Strategy string

const (
	EvictLRU    Strategy = "lru"    // least recently used image first
	EvictOldest Strategy = "oldest" // first stored image first
	EvictTTL    Strategy = "ttl"    // no size-based eviction at all: only TTLs
)

// Policy configures the cap and the sweeper (rfc GHA-006 §5, GHA-010).
type Policy struct {
	Limit     int64 // bytes; 0 = unlimited
	HardCap   bool  // refuse to store beyond Limit (Room); soft = sweeper only
	HighWater int   // percent of Limit that triggers a size sweep (default 90)
	LowWater  int   // percent to sweep down to (default 80)
	Strategy  Strategy
	MaxAge    time.Duration    // default TTL since last use (default 720h)
	Exclude   []*regexp.Regexp // registry/repo patterns never evicted (= pin rules)
	// Rules: per-image settings (rfc GHA-010). nil = defaults (MaxAge, Exclude).
	Rules *Rules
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

// NewEvictor returns an evictor and installs the hard cap on the store
// (exact: committed + in-flight bytes, enforced per written chunk). p must be
// validated.
func NewEvictor(s *Store, p Policy, now func() time.Time) *Evictor {
	if now == nil {
		now = time.Now
	}
	if p.HardCap && p.Limit > 0 {
		s.SetLimit(p.Limit)
	}
	return &Evictor{s: s, p: p, now: now}
}

// Room implements Options.Room: quick pre-check before starting an object
// (the store's reservation is the exact enforcement).
func (e *Evictor) Room(n int64) bool {
	if !e.p.HardCap || e.p.Limit <= 0 {
		return true
	}
	u, r := e.s.Usage()
	return u+r+n <= e.p.Limit
}

// Eviction reasons (metrics label).
const (
	ReasonTTL    = "ttl"
	ReasonFull   = "full"
	ReasonOrphan = "orphan"
)

// SweepResult reports one sweep.
type SweepResult struct {
	Before, After int64
	Removed       int   // objects
	Freed         int64 // bytes
	Images        int   // whole images evicted
	Reason        string
	Digests       map[string]bool  // removed digests (to forget tag/public state)
	ByReason      map[string]int64 // bytes freed per reason
	CountByReason map[string]int   // objects removed per reason
}

// settingsFor is the effective rule of an object: the strongest among the
// images (repos) it belongs to; objects without known repos get defaults.
func (e *Evictor) settingsFor(repos []string) Settings {
	def := e.defaults()
	if len(repos) == 0 {
		return def
	}
	var best Settings
	for i, r := range repos {
		s := e.settingsOf(r)
		if i == 0 || stronger(s, best) {
			best = s
		}
	}
	return best
}

func (e *Evictor) defaults() Settings {
	if e.p.Rules != nil {
		d := e.p.Rules.Default
		if d.MaxAge == 0 {
			d.MaxAge = e.p.MaxAge
		}
		return d
	}
	return Settings{Rule: DefaultRule, MaxAge: e.p.MaxAge, Cache: true}
}

func (e *Evictor) settingsOf(repo string) Settings {
	for _, re := range e.p.Exclude {
		if re.MatchString(repo) {
			s := e.defaults()
			s.Rule, s.Pin, s.MaxAge = "exclude:"+re.String(), true, 0
			return s
		}
	}
	s := e.defaults()
	if e.p.Rules != nil {
		s = e.p.Rules.For(repo)
	}
	if s.MaxAge == 0 && !s.Pin {
		s.MaxAge = e.p.MaxAge
	}
	return s
}

// image is a cached manifest/index with everything it references.
type image struct {
	root     string
	objects  map[string]bool // root + transitive children present in the store
	lastUsed time.Time       // newest use of any of its objects
	stored   time.Time       // first store of its root
	size     int64           // bytes only this image holds (computed per sweep)
	set      Settings
}

// graph builds images from the store snapshot. Child manifests of an index
// belong to the index's image; an object may belong to several images.
func (e *Evictor) graph(cands []Candidate) (map[string]*image, map[string]Candidate, map[string][]string) {
	byDg := make(map[string]Candidate, len(cands))
	for _, c := range cands {
		byDg[c.Digest] = c
	}
	kids := map[string][]string{} // manifest -> referenced digests (present)
	isChild := map[string]bool{}
	for _, c := range cands {
		if !c.Manifest {
			continue
		}
		body, _, ok := e.s.ManifestNoTouch(c.Digest)
		if !ok {
			continue
		}
		for _, d := range children(body) {
			kids[c.Digest] = append(kids[c.Digest], d)
			if bc, ok := byDg[d]; ok && bc.Manifest {
				isChild[d] = true
			}
		}
	}
	imgs := map[string]*image{}
	users := map[string][]string{} // object -> image roots using it
	for _, c := range cands {
		if !c.Manifest || isChild[c.Digest] {
			continue
		}
		im := &image{root: c.Digest, objects: map[string]bool{}, stored: c.Stored}
		var walk func(d string)
		walk = func(d string) {
			if im.objects[d] {
				return
			}
			oc, ok := byDg[d]
			if !ok {
				return
			}
			im.objects[d] = true
			if oc.LastUsed.After(im.lastUsed) {
				im.lastUsed = oc.LastUsed
			}
			for _, k := range kids[d] {
				walk(k)
			}
		}
		walk(c.Digest)
		im.set = e.settingsFor(byDg[c.Digest].Repos)
		imgs[c.Digest] = im
		for d := range im.objects {
			users[d] = append(users[d], c.Digest)
		}
	}
	return imgs, byDg, users
}

// Sweep removes, in this order: images past their TTL (since last use),
// orphan objects (no cached image references them) past the default TTL,
// then, above highWater (lru/oldest), whole images until lowWater. Pinned
// images are never removed; an object shared with an image that stays is
// kept.
func (e *Evictor) Sweep() SweepResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	res := SweepResult{Before: e.s.Used(), ByReason: map[string]int64{}, CountByReason: map[string]int{}}
	now := e.now()
	cands := e.s.Snapshot()
	imgs, byDg, users := e.graph(cands)
	gone := map[string]bool{} // images being removed

	remove := func(im *image, reason string) {
		gone[im.root] = true
		res.Images++
		for d := range im.objects {
			keep := false
			for _, u := range users[d] {
				if !gone[u] {
					keep = true // still used by an image that stays
					break
				}
			}
			if keep {
				continue
			}
			if n := e.s.Remove(d); n > 0 {
				res.Removed++
				res.Freed += n
				res.ByReason[reason] += n
				res.CountByReason[reason]++
				if res.Digests == nil {
					res.Digests = map[string]bool{}
				}
				res.Digests[d] = true
			}
		}
	}

	// 1. TTL per image
	var expired []*image
	for _, im := range imgs {
		if !im.set.Pin && im.set.MaxAge > 0 && now.Sub(im.lastUsed) > im.set.MaxAge {
			expired = append(expired, im)
		}
	}
	sort.Slice(expired, func(i, j int) bool { return expired[i].lastUsed.Before(expired[j].lastUsed) })
	for _, im := range expired {
		remove(im, ReasonTTL)
	}

	// 2. orphans: objects no image references, past their own TTL
	for d, c := range byDg {
		if len(users[d]) > 0 || c.Manifest && imgs[d] != nil {
			continue
		}
		set := e.settingsFor(c.Repos)
		if set.Pin || now.Sub(c.LastUsed) <= set.MaxAge {
			continue
		}
		if n := e.s.Remove(d); n > 0 {
			res.Removed++
			res.Freed += n
			res.ByReason[ReasonOrphan] += n
			res.CountByReason[ReasonOrphan]++
			if res.Digests == nil {
				res.Digests = map[string]bool{}
			}
			res.Digests[d] = true
		}
	}

	// 3. size: whole images (and loose objects no image references, as
	// single-object "images"), never pinned ones
	if e.p.Strategy != EvictTTL && e.p.Limit > 0 && e.s.Used()*100 > e.p.Limit*int64(e.p.HighWater) {
		target := e.p.Limit * int64(e.p.LowWater) / 100
		var order []*image
		for _, im := range imgs {
			if !gone[im.root] && !im.set.Pin {
				order = append(order, im)
			}
		}
		for d, c := range byDg {
			if len(users[d]) > 0 || res.Digests[d] {
				continue
			}
			if set := e.settingsFor(c.Repos); !set.Pin {
				order = append(order, &image{root: d, objects: map[string]bool{d: true}, lastUsed: c.LastUsed, stored: c.Stored, set: set})
			}
		}
		if e.p.Strategy == EvictOldest {
			sort.Slice(order, func(i, j int) bool { return order[i].stored.Before(order[j].stored) })
		} else {
			sort.Slice(order, func(i, j int) bool { return order[i].lastUsed.Before(order[j].lastUsed) })
		}
		for _, im := range order {
			if e.s.Used() <= target {
				break
			}
			remove(im, ReasonFull)
		}
	}

	switch {
	case res.ByReason[ReasonFull] > 0:
		res.Reason = fmt.Sprintf("above high water (%d%%), %s", e.p.HighWater, e.p.Strategy)
	case res.ByReason[ReasonTTL] > 0:
		res.Reason = ReasonTTL
	case res.ByReason[ReasonOrphan] > 0:
		res.Reason = "unreferenced"
	}
	res.After = e.s.Used()
	_ = e.s.SaveMeta(res.Removed > 0)
	return res
}

// Usage per rule: bytes held by images of each rule (an object shared by
// several rules counts once, for its strongest rule), and pinned bytes.
func (e *Evictor) Usage() (byRule map[string]int64, pinned int64) {
	cands := e.s.Snapshot()
	byRule = map[string]int64{}
	for _, c := range cands {
		set := e.settingsFor(c.Repos)
		byRule[set.Rule] += c.Size
		if set.Pin {
			pinned += c.Size
		}
	}
	return byRule, pinned
}
