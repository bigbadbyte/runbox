package hub

import (
	"fmt"
	"sync"
	"time"
)

// Capacity is what one sandbox books on the host.
type Capacity struct {
	CPUs     float64
	MemoryMB int64
	DiskMB   int64
}

// Request asks Admission for room for one sandbox.
type Request struct {
	Key      string // the sandbox the booking is for (unique per hub)
	Client   string
	Profile  string
	Need     Capacity
	Priority int
}

// Admission books host capacity before a sandbox is created and frees it
// when the sandbox is gone. Sandbox-count quotas (per client, per profile)
// are the hub's; this port decides about resources. Replace it to add
// queues, priorities or a shared budget across hosts.
type Admission interface {
	// Admit books req.Need for req.Key, or says why not.
	Admit(req Request) *Refusal
	// Force books an existing sandbox without checks (adoption).
	Force(key string, need Capacity)
	// Release frees key's booking. Idempotent.
	Release(key string)
}

// Ledger is the in-process Admission: fixed CPU, memory and disk totals. Zero
// totals are unlimited. Priority is not used yet: every request competes
// equally (no preemption, no queue).
type Ledger struct {
	CPUs       float64
	MemoryMB   int64
	DiskMB     int64
	RetryAfter time.Duration // suggested wait on refusal; 0 = DefaultRetryAfter

	mu     sync.Mutex
	booked map[string]Capacity
}

// DefaultRetryAfter is the retry hint when nothing better is known.
const DefaultRetryAfter = 30 * time.Second

var _ Admission = (*Ledger)(nil)

// Admit implements Admission.
func (l *Ledger) Admit(req Request) *Refusal {
	l.mu.Lock()
	defer l.mu.Unlock()
	used := l.usedLocked()
	if l.CPUs > 0 && used.CPUs+req.Need.CPUs > l.CPUs {
		return l.refuse("cpus", "cpu: need %g, free %g of %g", req.Need.CPUs, l.CPUs-used.CPUs, l.CPUs)
	}
	if l.MemoryMB > 0 && used.MemoryMB+req.Need.MemoryMB > l.MemoryMB {
		return l.refuse("memory", "memory: need %dMB, free %dMB of %dMB", req.Need.MemoryMB, l.MemoryMB-used.MemoryMB, l.MemoryMB)
	}
	if l.DiskMB > 0 && used.DiskMB+req.Need.DiskMB > l.DiskMB {
		return l.refuse("disk", "disk: need %dMB, free %dMB of %dMB", req.Need.DiskMB, l.DiskMB-used.DiskMB, l.DiskMB)
	}
	l.bookLocked(req.Key, req.Need)
	return nil
}

// Force implements Admission.
func (l *Ledger) Force(key string, need Capacity) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bookLocked(key, need)
}

// Release implements Admission.
func (l *Ledger) Release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.booked, key)
}

// Used is the capacity booked now.
func (l *Ledger) Used() Capacity {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.usedLocked()
}

func (l *Ledger) bookLocked(key string, need Capacity) {
	if l.booked == nil {
		l.booked = map[string]Capacity{}
	}
	l.booked[key] = need
}

func (l *Ledger) usedLocked() Capacity {
	var c Capacity
	for _, b := range l.booked {
		c.CPUs += b.CPUs
		c.MemoryMB += b.MemoryMB
		c.DiskMB += b.DiskMB
	}
	return c
}

// refuse is a refusal for lack of cause ("cpus", "memory", "disk").
func (l *Ledger) refuse(cause, f string, a ...any) *Refusal {
	return &Refusal{Reason: fmt.Sprintf(f, a...), RetryAfter: retryAfter(l.RetryAfter), Causes: []string{cause}}
}

func retryAfter(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultRetryAfter
	}
	return d
}
