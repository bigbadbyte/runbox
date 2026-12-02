package app

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/hub"
)

// Ledger books every runner's min against the host's allocatable capacity
// across all profiles (gha-scaleset's scaler.Ledger, rfc GHA-011). A runner
// holds its booking from the decision to start it (or its adoption) until
// its sandbox is gone. Runners without a min book nothing and are never
// gated. A nil *Ledger admits everything.
//
// No starvation: a profile that couldn't start a runner for lack of room
// queues a claim (priority, then first come). While claims wait, a start
// only goes ahead if, after it, every claim ahead of it would still fit once
// the runners it already waits for (booked before it) are gone, counting
// every runner booked after it. Running runners are never touched.
type Ledger struct {
	mu       sync.Mutex
	alloc    hub.Capacity
	booked   map[string]hub.Capacity // runner key -> min
	at       map[string]time.Time    // when it was booked (Force: zero)
	owner    map[string]string       // runner key -> profile (holders)
	claims   map[string]*claim       // profile -> its oldest waiting claim
	memAvail func() (int64, bool)    // MemAvailable in MiB; nil = skip
	now      func() time.Time
	seq      int
}

type claim struct {
	profile  string
	need     hub.Capacity
	priority int
	since    time.Time
	seq      int
}

// NewLedger returns a ledger for alloc (capacity - reserve). memAvail, if
// set, reports MemAvailable in MiB: a memory booking also needs that much
// really available.
func NewLedger(alloc hub.Capacity, memAvail func() (int64, bool)) *Ledger {
	return &Ledger{alloc: alloc, booked: map[string]hub.Capacity{}, at: map[string]time.Time{}, owner: map[string]string{},
		claims: map[string]*claim{}, memAvail: memAvail, now: time.Now}
}

func zero(c hub.Capacity) bool { return c.CPUs <= 0 && c.MemoryMB <= 0 && c.DiskMB <= 0 }

func add(a, b hub.Capacity) hub.Capacity {
	return hub.Capacity{CPUs: a.CPUs + b.CPUs, MemoryMB: a.MemoryMB + b.MemoryMB, DiskMB: a.DiskMB + b.DiskMB}
}

func sub(a, b hub.Capacity) hub.Capacity {
	return hub.Capacity{CPUs: a.CPUs - b.CPUs, MemoryMB: a.MemoryMB - b.MemoryMB, DiskMB: a.DiskMB - b.DiskMB}
}

// Allocatable is the capacity runner mins may book.
func (l *Ledger) Allocatable() hub.Capacity {
	if l == nil {
		return hub.Capacity{}
	}
	return l.alloc
}

// Booked is the sum of all bookings.
func (l *Ledger) Booked() hub.Capacity {
	if l == nil {
		return hub.Capacity{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bookedLocked()
}

func (l *Ledger) bookedLocked() hub.Capacity {
	var s hub.Capacity
	for _, c := range l.booked {
		s = add(s, c)
	}
	return s
}

// Refusal says why a start was deferred.
type Refusal struct {
	Short   []string // cpus, memory, disk, memAvailable
	Need    hub.Capacity
	Free    hub.Capacity
	Blocked string // profile whose waiting claim this start would delay
	Holders string // who holds the room (profile=count)
}

func (r *Refusal) Error() string {
	if r.Blocked != "" {
		return fmt.Sprintf("room is reserved for waiting profile %s (need %s, free %s)", r.Blocked, capString(r.Need), capString(r.Free))
	}
	return fmt.Sprintf("not enough %s (need %s, free %s; held by %s)", strings.Join(r.Short, ","), capString(r.Need),
		capString(r.Free), r.Holders)
}

// Admission causes besides the Short resources (gha-scaleset's
// admission_deferred_total resource and queue_length reason labels).
const (
	CauseReserved = "reserved" // room held for a waiting profile
	CauseSlots    = "slots"    // the global runner cap
)

// Causes are r's metric causes: "reserved" when another profile's claim
// blocks it, else the short resources.
func (r *Refusal) Causes() []string {
	if r.Blocked != "" {
		return []string{CauseReserved}
	}
	return append([]string(nil), r.Short...)
}

// TryBook books need for runner key of profile; idempotent per key. On
// refusal the profile's claim is queued (or kept); it is cleared once the
// profile books or Withdraw is called.
func (l *Ledger) TryBook(profile, key string, need hub.Capacity, priority int) *Refusal {
	if l == nil || zero(need) {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.booked[key]; ok {
		return nil
	}
	if r := l.refusalLocked(profile, need, priority); r != nil {
		l.claimLocked(profile, need, priority)
		return r
	}
	l.booked[key], l.at[key], l.owner[key] = need, l.now(), profile
	delete(l.claims, profile)
	return nil
}

func (l *Ledger) refusalLocked(profile string, need hub.Capacity, priority int) *Refusal {
	free := sub(l.alloc, l.bookedLocked())
	if s := short(need, free); len(s) > 0 {
		return &Refusal{Short: s, Need: need, Free: free, Holders: l.holdersLocked()}
	}
	if need.MemoryMB > 0 && l.memAvail != nil {
		if avail, ok := l.memAvail(); ok && avail < need.MemoryMB {
			return &Refusal{Short: []string{"memAvailable"}, Need: need, Free: hub.Capacity{CPUs: free.CPUs, MemoryMB: avail, DiskMB: free.DiskMB},
				Holders: "outside the adapter (MemAvailable)"}
		}
	}
	if blocker, s := l.blockedByLocked(profile, need, priority); blocker != "" {
		return &Refusal{Short: s, Need: need, Free: free, Blocked: blocker}
	}
	return nil
}

// blockedByLocked: the first claim ahead of profile that booking need
// would starve, and what it would run short of.
func (l *Ledger) blockedByLocked(profile string, need hub.Capacity, priority int) (string, []string) {
	mine := l.claims[profile]
	for _, c := range l.orderLocked() {
		if c.profile == profile || (mine != nil && !ahead(c, mine)) || (mine == nil && c.priority < priority) {
			continue
		}
		if s := short(c.need, sub(sub(l.alloc, l.bookedAfterLocked(c.since)), need)); len(s) > 0 {
			return c.profile, s
		}
	}
	return "", nil
}

func (l *Ledger) bookedAfterLocked(t time.Time) hub.Capacity {
	var later hub.Capacity
	for k, b := range l.booked {
		if l.at[k].After(t) {
			later = add(later, b)
		}
	}
	return later
}

// ahead: a is served before b (priority, then first come).
func ahead(a, b *claim) bool {
	if a.priority != b.priority {
		return a.priority > b.priority
	}
	return a.seq < b.seq
}

func (l *Ledger) orderLocked() []*claim {
	out := make([]*claim, 0, len(l.claims))
	for _, c := range l.claims {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return ahead(out[i], out[j]) })
	return out
}

func (l *Ledger) claimLocked(profile string, need hub.Capacity, priority int) {
	if c, ok := l.claims[profile]; ok {
		c.need, c.priority = need, priority // keeps its place
		return
	}
	l.seq++
	l.claims[profile] = &claim{profile: profile, need: need, priority: priority, since: l.now(), seq: l.seq}
}

func (l *Ledger) holdersLocked() string {
	n := map[string]int{}
	for _, p := range l.owner {
		n[p]++
	}
	parts := make([]string, 0, len(n))
	for p, c := range n {
		parts = append(parts, fmt.Sprintf("%s=%d", p, c))
	}
	if len(parts) == 0 {
		return "nobody"
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

// Force books key of profile without checks (adopted runners exist).
func (l *Ledger) Force(profile, key string, need hub.Capacity) {
	if l == nil || zero(need) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.booked[key]; !ok {
		l.booked[key], l.at[key], l.owner[key] = need, time.Time{}, profile // older than any claim
	}
}

// Release frees key's booking. Idempotent.
func (l *Ledger) Release(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.booked, key)
	delete(l.at, key)
	delete(l.owner, key)
	l.mu.Unlock()
}

// Withdraw drops profile's waiting claim (it no longer wants a runner).
func (l *Ledger) Withdraw(profile string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.claims, profile)
	l.mu.Unlock()
}

// Waiting is since when profile has been waiting for room (zero = not).
func (l *Ledger) Waiting(profile string) time.Time {
	if l == nil {
		return time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.claims[profile]; ok {
		return c.since
	}
	return time.Time{}
}

// FreeSlots is how many more runners of need for profile could book now,
// one after the other, by TryBook's rules; -1 = unlimited (no ledger or no
// min). Nothing is booked; capped at limit.
func (l *Ledger) FreeSlots(profile string, need hub.Capacity, priority, limit int) int {
	if l == nil || zero(need) {
		return -1
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	avail, haveAvail := int64(0), false
	if need.MemoryMB > 0 && l.memAvail != nil {
		avail, haveAvail = l.memAvail()
	}
	var extra hub.Capacity
	n := 0
	for ; n < limit; n++ {
		with := add(extra, need)
		if len(short(with, sub(l.alloc, l.bookedLocked()))) > 0 || (haveAvail && avail < with.MemoryMB) {
			break
		}
		if blocker, _ := l.blockedByLocked(profile, with, priority); blocker != "" {
			break
		}
		extra = with
	}
	return n
}
