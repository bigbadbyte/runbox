package app

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/hub"
)

// admRes resolves a root config doc (aux profiles allowed).
func admRes(t *testing.T, extra string) *config.Resolved {
	t.Helper()
	c := config.Default()
	if err := config.LoadBytes(c, []byte("url: https://github.com/acme\ntoken: t\nmaxRunners: 10\n"+extra), "config"); err != nil {
		t.Fatal(err)
	}
	r, err := config.Resolve(c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBudget(t *testing.T) {
	if NewBudget(0) != nil {
		t.Fatal("0 = unlimited (nil)")
	}
	var nb *Budget
	if !nb.TryAcquire("a") || nb.Used() != 0 || nb.Limit() != 0 {
		t.Fatal("nil budget")
	}
	nb.Force("a")
	nb.Release("a")
	nb.SetLimit(3)
	b := NewBudget(2)
	if !b.TryAcquire("a") || !b.TryAcquire("a") || !b.TryAcquire("b") || b.TryAcquire("c") {
		t.Fatal("cap 2, idempotent per key")
	}
	b.Force("c")
	if b.Used() != 3 {
		t.Fatalf("forced above cap: %d", b.Used())
	}
	b.Release("c")
	b.Release("c")
	b.SetLimit(0)
	b.SetLimit(3)
	if b.Limit() != 3 || !b.TryAcquire("c") {
		t.Fatal("raised cap")
	}
}

func TestLedgerBooks(t *testing.T) {
	var nl *Ledger
	if nl.TryBook("p", "k", hub.Capacity{CPUs: 1}, 0) != nil || nl.FreeSlots("p", hub.Capacity{CPUs: 1}, 0, 5) != -1 ||
		!nl.Waiting("p").IsZero() || nl.Allocatable() != (hub.Capacity{}) || nl.Booked() != (hub.Capacity{}) {
		t.Fatal("nil ledger admits all")
	}
	nl.Force("p", "k", hub.Capacity{CPUs: 1})
	nl.Release("k")
	nl.Withdraw("p")
	avail, known := int64(1<<20), true
	l := NewLedger(hub.Capacity{CPUs: 8, MemoryMB: 16384}, func() (int64, bool) { return avail, known })
	need := hub.Capacity{CPUs: 2, MemoryMB: 2048}
	if l.TryBook("p", "x", hub.Capacity{}, 0) != nil || l.FreeSlots("p", hub.Capacity{}, 0, 5) != -1 {
		t.Fatal("no min: never gated")
	}
	if n := l.FreeSlots("p", need, 0, 10); n != 4 {
		t.Fatalf("8 CPUs / 2: 4, got %d", n)
	}
	for _, k := range []string{"a", "b", "c", "c"} {
		if r := l.TryBook("p", k, need, 0); r != nil {
			t.Fatalf("book %s: %v", k, r)
		}
	}
	if l.Booked().CPUs != 6 {
		t.Fatalf("booked %+v", l.Booked())
	}
	l.Force("q", "d", need)
	l.Force("q", "d", need)
	r := l.TryBook("p", "e", need, 0)
	if r == nil || !strings.Contains(r.Error(), "not enough cpus") || !strings.Contains(r.Error(), "p=3 q=1") {
		t.Fatalf("full: %v", r)
	}
	if l.Waiting("p").IsZero() {
		t.Fatal("refused profile waits")
	}
	l.Withdraw("p")
	l.Release("d")
	avail = 1024
	if r := l.TryBook("p", "e", need, 0); r == nil || !strings.Contains(r.Error(), "memAvailable") {
		t.Fatalf("memAvailable: %v", r)
	}
	if n := l.FreeSlots("p", need, 0, 10); n != 0 {
		t.Fatalf("memAvailable caps slots: %d", n)
	}
	known = false
	if n := l.FreeSlots("p", need, 0, 10); n != 1 {
		t.Fatalf("unknown MemAvailable: ledger only, got %d", n)
	}
	l.Release("a")
	l.Release("b")
	l.Release("c")
	if l.TryBook("p", "e", need, 0) != nil || !l.Waiting("p").IsZero() {
		t.Fatal("booking clears the claim")
	}
	if NewLedger(hub.Capacity{}, nil).holdersLocked() != "nobody" {
		t.Fatal("no holders")
	}
}

// A waiting claim ahead (higher priority, or first come) holds room back
// from later starts of other profiles: no starvation.
func TestLedgerNoStarvation(t *testing.T) {
	l := NewLedger(hub.Capacity{CPUs: 4}, nil)
	now := time.Unix(1000, 0)
	l.now = func() time.Time { now = now.Add(time.Second); return now }
	small, big := hub.Capacity{CPUs: 1}, hub.Capacity{CPUs: 3}
	for _, k := range []string{"s1", "s2"} {
		if r := l.TryBook("small", k, small, 0); r != nil {
			t.Fatal(r)
		}
	}
	if r := l.TryBook("big", "b1", big, 5); r == nil {
		t.Fatal("big doesn't fit yet")
	}
	if r := l.TryBook("small", "s3", small, 0); r != nil {
		t.Fatalf("big still fits once the runners booked before its claim go: %v", r)
	}
	r := l.TryBook("small", "s4", small, 0)
	if r == nil || r.Blocked != "big" || !strings.Contains(r.Error(), "reserved for waiting profile big") {
		t.Fatalf("small would starve big: %v", r)
	}
	if n := l.FreeSlots("small", small, 0, 5); n != 0 {
		t.Fatalf("no slots past the waiting claim: %d", n)
	}
	l.TryBook("big", "b1", big, 7) // a refused retry keeps its place, updates need/priority
	if len(l.claims) != 2 || l.claims["big"].priority != 7 {
		t.Fatalf("claims %+v", l.claims)
	}
	l.Withdraw("small")
	l.Release("s1")
	l.Release("s2")
	l.Release("s3")
	if r := l.TryBook("big", "b1", big, 7); r != nil {
		t.Fatalf("big gets its room: %v", r)
	}
	if r := l.TryBook("small", "s5", small, 0); r != nil {
		t.Fatalf("then small: %v", r)
	}
	a, b := &claim{priority: 1, seq: 2}, &claim{priority: 1, seq: 1}
	if ahead(a, b) || !ahead(b, a) {
		t.Fatal("first come within a priority")
	}
}

func TestNewAdmission(t *testing.T) {
	fakeDisk(t, map[string]int64{"/": 50000})
	if _, err := NewAdmission(admRes(t, "runner: {resources: {min: {cpus: 4}}}\nhost: {capacity: {cpus: 2}}\n")); err == nil ||
		!strings.Contains(err.Error(), "exceeds") || !strings.Contains(err.Error(), "profile default") {
		t.Fatalf("min over the host: %v", err)
	}
	a, err := NewAdmission(admRes(t, "runner: {priority: 4, resources: {min: {cpus: 2}}}\n"+
		"host: {capacity: {cpus: 8, memoryMB: 1000}}\naux: {big: {name: big, url: https://github.com/acme, runner: {resources: {min: {cpus: 3}}}}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if d := a.Demand(Profile); d.Need.CPUs != 2 || d.Priority != 4 {
		t.Fatalf("root demand %+v", d)
	}
	if d := a.Demand("gha-big"); d.Need.CPUs != 3 {
		t.Fatalf("aux demand %+v", d)
	}
	if a.Budget.Limit() != 10 {
		t.Fatalf("budget %d", a.Budget.Limit())
	}
}

// Admit books the profile's min, then a global slot; Force and Release
// undo both; Fits counts what fits, capped by the global budget.
func TestAdmissionAdmit(t *testing.T) {
	a := &Admission{Ledger: NewLedger(hub.Capacity{CPUs: 8}, nil), Budget: NewBudget(3), demand: map[string]Demand{}}
	c := config.Default()
	c.Run.Resources.Min.CPUs = 2
	if err := a.Set("gha", c); err != nil {
		t.Fatal(err)
	}
	c.Run.Resources.Min.CPUs = 9
	if err := a.Set("gha", c); err == nil {
		t.Fatal("min over the host")
	}
	for _, k := range []string{"gha/a", "gha/b"} {
		if r := a.Admit(hub.Request{Profile: "gha", Key: k}); r != nil {
			t.Fatal(r)
		}
	}
	if r := a.Admit(hub.Request{Profile: "other", Key: "other/x"}); r != nil {
		t.Fatalf("no demand: only the budget: %v", r)
	}
	r := a.Admit(hub.Request{Profile: "gha", Key: "gha/c"})
	if r == nil || !strings.Contains(r.Reason, "global runner cap") || a.Ledger.Booked().CPUs != 4 || !slices.Equal(r.Causes, []string{CauseSlots}) {
		t.Fatalf("cap: %v %+v", r, a.Ledger.Booked())
	}
	a.Release("other/x")
	a.Force("gha/d", hub.Capacity{})
	if a.Ledger.Booked().CPUs != 6 || a.Budget.Used() != 3 {
		t.Fatalf("force %+v %d", a.Ledger.Booked(), a.Budget.Used())
	}
	a.Release("gha/d")
	a.Ledger.TryBook("gha", "gha/z", hub.Capacity{CPUs: 99}, 0)
	a.Withdraw("gha")
	if !a.Ledger.Waiting("gha").IsZero() {
		t.Fatal("withdrawn")
	}
	c.Run.Resources.Min.CPUs = 2
	if a.Fits("gha", c) != nil || (*Admission)(nil).Fits("gha", c) != nil {
		t.Fatal("advertise maxRunners: no Fits")
	}
	c.Run.Resources.Advertise = AdvertiseAdmittable
	c.MaxRunners = 10
	if n := a.Fits("gha", c)(); n != 1 {
		t.Fatalf("budget 3, 2 used: 1, got %d", n)
	}
	a.Budget = nil
	if n := a.Fits("gha", c)(); n != 2 {
		t.Fatalf("8-4 CPUs / 2: 2, got %d", n)
	}
	a.demand["gha"] = Demand{}
	a.Budget = NewBudget(5)
	a.Budget.TryAcquire("gha/a")
	if n := a.Fits("gha", c)(); n != 4 {
		t.Fatalf("no min: budget's free slots 5-1, got %d", n)
	}
}

// admCfg is the root profile's config of a doc.
func admCfg(t *testing.T, extra string) *config.Config {
	t.Helper()
	return admRes(t, extra).Profiles[0].Config
}

func TestNamesOf(t *testing.T) {
	if n := NamesOf(config.DefaultProfile); n != (Names{Client, Profile, Owner}) || StoreProfile(config.DefaultProfile) != "root" {
		t.Fatalf("root %+v", n)
	}
	if n := NamesOf("big"); n != (Names{"gha-big", "gha-big", "gha-big"}) || StoreProfile("big") != "big" {
		t.Fatalf("aux %+v", n)
	}
	long := strings.Repeat("x", 32)
	n := NamesOf(long)
	if len(n.Profile) != 32 || n.Profile == NamesOf(long+"y").Profile || !strings.HasPrefix(n.Profile, "gha-xxx") {
		t.Fatalf("long %q", n.Profile)
	}
}

// A hub refusal keeps the ledger's reason; the global cap releases the
// booked min.
func TestAdmitLedgerRefusal(t *testing.T) {
	a := &Admission{Ledger: NewLedger(hub.Capacity{CPUs: 1}, nil), demand: map[string]Demand{"gha": {Need: hub.Capacity{CPUs: 1}}}}
	if r := a.Admit(hub.Request{Profile: "gha", Key: "gha/a"}); r != nil {
		t.Fatal(r)
	}
	r := a.Admit(hub.Request{Profile: "gha", Key: "gha/b"})
	if r == nil || !strings.Contains(r.Reason, "not enough cpus") || !slices.Equal(r.Causes, []string{"cpus"}) {
		t.Fatalf("%v", r)
	}
	if c := (&Refusal{Blocked: "big", Short: []string{"cpus"}}).Causes(); !slices.Equal(c, []string{CauseReserved}) {
		t.Fatalf("blocked: %v", c)
	}
}
