package app

import (
	"fmt"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/hub"
)

// Budget caps runner sandboxes across all profiles (root maxRunners,
// gha-scaleset's scaler.Budget). Slots are keyed by runner, so taking or
// releasing twice never changes the count. A nil *Budget is unlimited.
type Budget struct {
	mu    sync.Mutex
	limit int
	held  map[string]struct{}
}

// NewBudget returns a Budget, or nil when limit <= 0 (unlimited).
func NewBudget(limit int) *Budget {
	if limit <= 0 {
		return nil
	}
	return &Budget{limit: limit, held: map[string]struct{}{}}
}

// TryAcquire takes a slot for key; false when the cap is reached.
func (b *Budget) TryAcquire(key string) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.held[key]; ok {
		return true
	}
	if len(b.held) >= b.limit {
		return false
	}
	b.held[key] = struct{}{}
	return true
}

// Force takes a slot for key even above the cap (adopted runners).
func (b *Budget) Force(key string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.held[key] = struct{}{}
	b.mu.Unlock()
}

// Release returns key's slot. Idempotent.
func (b *Budget) Release(key string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	delete(b.held, key)
	b.mu.Unlock()
}

// SetLimit changes the cap (root maxRunners reloaded); slots held above a
// lower cap are kept until released. limit <= 0 is ignored.
func (b *Budget) SetLimit(limit int) {
	if b == nil || limit <= 0 {
		return
	}
	b.mu.Lock()
	b.limit = limit
	b.mu.Unlock()
}

// Used is the number of slots taken; Limit the cap (0 = unlimited).
func (b *Budget) Used() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.held)
}

// Limit is the cap (0 for a nil Budget).
func (b *Budget) Limit() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limit
}

// Demand is what one hub profile's runners book: runner.resources.min and
// runner.priority.
type Demand struct {
	Need     hub.Capacity
	Priority int
}

// Admission is the hub's admission for all profiles: each runner books its
// profile's min in the shared Ledger and a slot in the global Budget, as
// gha-scaleset's scaler does before starting one.
type Admission struct {
	Ledger *Ledger
	Budget *Budget
	mu     sync.RWMutex
	demand map[string]Demand // hub profile -> its demand
}

var _ hub.Admission = (*Admission)(nil)

// NewAdmission is the admission for res: the ledger over the host's
// allocatable capacity, the budget of root maxRunners and every profile's
// demand. A min the host can never give is an error.
func NewAdmission(res *config.Resolved) (*Admission, error) {
	a := &Admission{Ledger: NewLedger(HostCapacity(res.Host), MemAvailableMB), Budget: NewBudget(res.GlobalMax),
		demand: map[string]Demand{}}
	for _, p := range res.Profiles {
		if err := a.Set(NamesOf(p.ID).Profile, p.Config); err != nil {
			return nil, fmt.Errorf("profile %s: %w", p.ID, err)
		}
	}
	return a, nil
}

// Set sets hub profile's demand from c (a started or reloaded profile).
func (a *Admission) Set(profile string, c *config.Config) error {
	m := c.Run.Resources.Min
	need := hub.Capacity{CPUs: m.CPUs, MemoryMB: m.MemoryMB, DiskMB: m.DiskMB}
	alloc := a.Ledger.Allocatable()
	if s := short(need, alloc); len(s) > 0 {
		return fmt.Errorf("runner.resources.min (%s) exceeds what the host can give runners (%s) in %s; "+
			"lower the min, or raise host.capacity / lower host.reserve", capString(need), capString(alloc), strings.Join(s, ","))
	}
	a.mu.Lock()
	a.demand[profile] = Demand{Need: need, Priority: c.Run.Priority}
	a.mu.Unlock()
	return nil
}

// Demand is hub profile's demand (zero if unknown).
func (a *Admission) Demand(profile string) Demand {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.demand[profile]
}

// Admit implements hub.Admission: the profile's min, then a global slot.
func (a *Admission) Admit(req hub.Request) *hub.Refusal {
	d := a.Demand(req.Profile)
	if r := a.Ledger.TryBook(req.Profile, req.Key, d.Need, d.Priority); r != nil {
		return &hub.Refusal{Reason: r.Error(), RetryAfter: hub.DefaultRetryAfter, Causes: r.Causes()}
	}
	if !a.Budget.TryAcquire(req.Key) {
		a.Ledger.Release(req.Key)
		return &hub.Refusal{Reason: fmt.Sprintf("global runner cap reached (maxRunners %d)", a.Budget.Limit()),
			RetryAfter: hub.DefaultRetryAfter, Causes: []string{CauseSlots}}
	}
	return nil
}

// Force implements hub.Admission (adoption). The hub's key starts with the
// client, which is the profile's name too (NamesOf).
func (a *Admission) Force(key string, _ hub.Capacity) {
	profile, _, _ := strings.Cut(key, "/")
	a.Ledger.Force(profile, key, a.Demand(profile).Need)
	a.Budget.Force(key)
}

// Release implements hub.Admission.
func (a *Admission) Release(key string) {
	a.Ledger.Release(key)
	a.Budget.Release(key)
}

// Withdraw drops hub profile's waiting claim (its scaler reached its target).
func (a *Admission) Withdraw(profile string) { a.Ledger.Withdraw(profile) }

// AdvertiseAdmittable is runner.resources.advertise's "advertise what fits".
const AdvertiseAdmittable = "admittable"

// Fits is the scaler's Fits for c on hub profile: nil (advertise
// maxRunners) unless runner.resources.advertise is admittable.
func (a *Admission) Fits(profile string, c *config.Config) func() int {
	if a == nil || c.Run.Resources.Advertise != AdvertiseAdmittable {
		return nil
	}
	return func() int {
		d := a.Demand(profile)
		n := a.Ledger.FreeSlots(profile, d.Need, d.Priority, c.MaxRunners)
		if lim := a.Budget.Limit(); lim > 0 {
			free := max(0, lim-a.Budget.Used())
			if n < 0 || n > free {
				n = free
			}
		}
		return n
	}
}
