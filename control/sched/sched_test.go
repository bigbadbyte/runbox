package sched

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time      { return c.t }
func (c *fakeClock) Add(d time.Duration) { c.t = c.t.Add(d) }
func newQ() (*Queue, *fakeClock) {
	c := &fakeClock{t: time.Unix(1000, 0)}
	return New(c, time.Minute), c
}
func enq(t *testing.T, q *Queue, it Item) {
	t.Helper()
	_, err := q.Enqueue(it)
	mustOK(t, err)
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func leaseID(t *testing.T, q *Queue, labels ...string) string {
	t.Helper()
	l, ok := q.Lease("w", labels)
	if !ok {
		return ""
	}
	mustOK(t, q.Complete(l))
	return l.ID
}

func TestPriorityAndOrder(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "a"})
	enq(t, q, Item{ID: "b", Priority: 5})
	enq(t, q, Item{ID: "c"})
	enq(t, q, Item{ID: "d", Priority: 5})
	var got []string
	for id := leaseID(t, q); id != ""; id = leaseID(t, q) {
		got = append(got, id)
	}
	if fmt.Sprint(got) != "[b d a c]" {
		t.Fatal(got)
	}
	if _, err := q.Enqueue(Item{ID: "a"}); !errors.Is(err, ErrDuplicate) {
		t.Fatal(err)
	}
}

func TestLabels(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "gpu", Labels: []string{"linux", "gpu"}})
	if id := leaseID(t, q, "linux"); id != "" {
		t.Fatal(id)
	}
	if id := leaseID(t, q, "gpu", "linux", "x"); id != "gpu" {
		t.Fatal(id)
	}
	enq(t, q, Item{ID: "any", Labels: []string{"arm"}})
	if id := leaseID(t, q, AnyLabel); id != "any" {
		t.Fatal(id)
	}
}

// An untrusted job goes only to a worker that lists UntrustedLabel itself
// (AnyLabel isn't enough: such a worker may give no isolation).
func TestUntrusted(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "fork", Labels: []string{"linux"}, Untrusted: true})
	if id := leaseID(t, q, AnyLabel); id != "" {
		t.Fatal("any:", id)
	}
	if n := q.Pending([]string{AnyLabel, "linux"}); n != 0 {
		t.Fatal("pending:", n)
	}
	if id := leaseID(t, q, "linux", UntrustedLabel); id != "fork" {
		t.Fatal(id)
	}
	enq(t, q, Item{ID: "fork2", Untrusted: true})
	if id := leaseID(t, q, AnyLabel, UntrustedLabel); id != "fork2" {
		t.Fatal("any+untrusted:", id)
	}
}

// A job goes only to a worker whose capacity fits its needs (0: no limit,
// or nothing needed); Pending counts the same way.
func TestAdmission(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "big", Priority: 1, Needs: Resources{CPUs: 4, MemoryMB: 8192}})
	enq(t, q, Item{ID: "small", Needs: Resources{CPUs: 1}})
	small := Resources{CPUs: 2, MemoryMB: 4096, DiskMB: 100}
	if n := q.PendingWithin([]string{AnyLabel}, small); n != 1 {
		t.Fatal("pending:", n)
	}
	if l, ok := q.Offer(Offer{Worker: "w", Labels: []string{AnyLabel}, Capacity: small}); !ok || l.ID != "small" || l.Worker != "w" {
		t.Fatal(l, ok)
	}
	if _, ok := q.LeaseWithin("w", []string{AnyLabel}, Resources{CPUs: 8, MemoryMB: 4096}); ok {
		t.Fatal("leased past memory")
	}
	if l, ok := q.LeaseWithin("w", []string{AnyLabel}, Resources{CPUs: 4}); !ok || l.ID != "big" {
		t.Fatal("unlimited memory:", l, ok)
	}
}

func TestResourcesFit(t *testing.T) {
	need := Resources{CPUs: 1.5, MemoryMB: 10, DiskMB: 5}
	for c, want := range map[Resources]bool{
		{}:                                   true,
		{CPUs: 1.5, MemoryMB: 10, DiskMB: 5}: true,
		{CPUs: 1}:                            false,
		{MemoryMB: 9}:                        false,
		{DiskMB: 4}:                          false,
		{CPUs: 2, MemoryMB: 99, DiskMB: 99}:  true,
	} {
		if got := need.Fits(c); got != want {
			t.Errorf("%+v: %v", c, got)
		}
	}
	if m := need.Max(Resources{CPUs: 1, MemoryMB: 20}); m != (Resources{CPUs: 1.5, MemoryMB: 20, DiskMB: 5}) || need.IsZero() || !(Resources{}).IsZero() {
		t.Fatal(m)
	}
}

func TestPending(t *testing.T) {
	q, c := newQ()
	enq(t, q, Item{ID: "a", Labels: []string{"linux"}})
	enq(t, q, Item{ID: "b", Labels: []string{"linux", "gpu"}})
	enq(t, q, Item{ID: "g1", Group: "g"})
	enq(t, q, Item{ID: "g2", Group: "g"})
	if n := q.Pending([]string{"linux"}); n != 2 { // a, g1 (g2 waits for g1)
		t.Fatal(n)
	}
	if n := q.Pending([]string{AnyLabel}); n != 3 {
		t.Fatal(n)
	}
	l, _ := q.Lease("w", []string{"linux"})
	if n := q.Pending([]string{"linux"}); n != 1 {
		t.Fatal(l, n)
	}
	c.Add(2 * time.Minute) // the lease runs out: pending again
	if n := q.Pending([]string{"linux"}); n != 2 {
		t.Fatal(n)
	}
}

func TestLeaseExpiryAndFencing(t *testing.T) {
	q, c := newQ()
	enq(t, q, Item{ID: "a"})
	l1, _ := q.Lease("w1", nil)
	c.Add(30 * time.Second)
	l1, err := q.Heartbeat(l1)
	mustOK(t, err)
	c.Add(50 * time.Second) // still inside the renewed lease
	if got := q.Expire(); len(got) != 0 {
		t.Fatal(got)
	}
	c.Add(20 * time.Second)
	if got := q.Expire(); fmt.Sprint(got) != "[a]" {
		t.Fatal(got)
	}
	if s, _ := q.State("a"); s != Pending {
		t.Fatal(s)
	}
	l2, ok := q.Lease("w2", nil)
	if !ok || l2.Attempt != 2 {
		t.Fatal(l2)
	}
	if err := q.Complete(l1); !errors.Is(err, ErrStale) {
		t.Fatal("old lease completed:", err)
	}
	if _, err := q.Heartbeat(l1); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	mustOK(t, q.Complete(l2))
	if err := q.Complete(l2); !errors.Is(err, ErrStale) {
		t.Fatal("double complete:", err)
	}
}

func TestUnknownJob(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "a"})
	l, _ := q.Lease("w", nil)
	mustOK(t, q.Complete(l))
	if err := q.Complete(Lease{ID: "zz"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if s, ok := q.State("a"); s != Done || !ok {
		t.Fatal(s)
	}
	if _, ok := q.State("zz"); ok {
		t.Fatal("zz")
	}
}

// An expired lease is noticed by Lease itself: the job goes to the next
// worker, and the first can no longer complete it.
func TestNoDoubleRun(t *testing.T) {
	q, c := newQ()
	enq(t, q, Item{ID: "a"})
	l1, _ := q.Lease("w1", nil)
	c.Add(2 * time.Minute)
	l2, ok := q.Lease("w1", nil) // same worker name, new attempt
	if !ok || l2.Attempt != 2 {
		t.Fatal(l2)
	}
	if err := q.Complete(l1); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	mustOK(t, q.Complete(l2))
}

func TestConcurrentLeases(t *testing.T) {
	q, _ := newQ()
	for i := range 50 {
		enq(t, q, Item{ID: fmt.Sprint(i)})
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for {
				l, ok := q.Lease(fmt.Sprint("w", w), nil)
				if !ok {
					return
				}
				mu.Lock()
				seen[l.ID]++
				mu.Unlock()
				_ = q.Complete(l)
			}
		})
	}
	wg.Wait()
	for id, n := range seen {
		if n != 1 {
			t.Fatal(id, n)
		}
	}
	if len(seen) != 50 {
		t.Fatal(len(seen))
	}
}

func TestCancel(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "a"})
	l, _ := q.Lease("w", nil)
	mustOK(t, q.Cancel("a"))
	if err := q.Complete(l); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err := q.Cancel("a"); !errors.Is(err, ErrFinished) {
		t.Fatal(err)
	}
	if err := q.Cancel("zz"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if !slices.Equal(q.Expire(), nil) {
		t.Fatal("nothing to expire")
	}
}

// Leases lists the live leases by worker; expired ones are gone.
func TestLeases(t *testing.T) {
	q, c := newQ()
	if got := q.Leases(); got == nil || len(got) != 0 {
		t.Fatal(got)
	}
	for _, id := range []string{"a", "b", "c"} {
		enq(t, q, Item{ID: id})
	}
	q.Lease("w2", nil)
	q.Lease("w1", nil)
	c.Add(30 * time.Second)
	q.Lease("w1", nil)
	got := q.Leases()
	if len(got) != 3 || got[0].Worker != "w1" || got[0].ID != "b" || got[1].ID != "c" || got[2].Worker != "w2" {
		t.Fatal(got)
	}
	c.Add(45 * time.Second)
	if got := q.Leases(); len(got) != 1 || got[0].ID != "c" {
		t.Fatal(got)
	}
}
