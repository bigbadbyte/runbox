// Package sched is the control plane's job queue (RFC 005 design 4). It is
// pure: no I/O, time comes from a Clock. Jobs wait by priority, then
// arrival; a worker leases a job whose runs-on labels it has; a lease lives
// while the worker heartbeats, and an expired lease puts the job back in
// the queue. Each lease carries an attempt number: a worker holding an old
// lease can neither heartbeat nor complete (fencing), so a job finished by
// one worker is never also finished by another.
//
// Concurrency groups follow GitHub: per group at most one job is active
// (leased, or waiting to run again) and one pending; a newer pending job
// cancels the older pending one, and with cancel-in-progress it also
// cancels the active one.
package sched

import (
	"errors"
	"sort"
	"sync"
	"time"
)

var (
	ErrDuplicate = errors.New("sched: job already queued")
	ErrNotFound  = errors.New("sched: no such job")
	ErrStale     = errors.New("sched: lease is no longer valid")
	ErrFinished  = errors.New("sched: job already finished")
)

// AnyLabel in a worker's labels serves every job, whatever its labels,
// except untrusted ones.
const AnyLabel = "*"

// UntrustedLabel in a worker's labels lets it lease untrusted jobs (fork
// pull requests); give it only to workers that isolate them (QUESTIONS.md Q32).
const UntrustedLabel = "untrusted"

// Clock is the queue's time (a fake in tests).
type Clock interface{ Now() time.Time }

// State is where a job is.
type State string

const (
	Pending   State = "pending"
	Leased    State = "leased"
	Done      State = "done"
	Cancelled State = "cancelled"
)

// Item is a job to queue.
type Item struct {
	ID               string
	Priority         int      // higher first
	Labels           []string // runs-on: a worker needs all of them
	Group            string   // concurrency group ("": none)
	CancelInProgress bool
	Untrusted        bool      // only workers with UntrustedLabel lease it
	Needs            Resources // only workers whose capacity fits lease it
}

// Lease is a worker's hold on a job.
type Lease struct {
	ID      string
	Attempt int
	Worker  string
	Expires time.Time
}

type entry struct {
	Item
	seq     int64
	state   State
	attempt int
	worker  string
	expires time.Time
}

type group struct{ active, pending string }

// Queue is safe for concurrent use.
type Queue struct {
	mu     sync.Mutex
	clock  Clock
	ttl    time.Duration
	seq    int64
	items  map[string]*entry
	groups map[string]*group
}

// New returns a queue whose leases last ttl past each heartbeat.
func New(clock Clock, ttl time.Duration) *Queue {
	return &Queue{clock: clock, ttl: ttl, items: map[string]*entry{}, groups: map[string]*group{}}
}

// State returns a job's state.
func (q *Queue) State(id string) (State, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	e, ok := q.items[id]
	if !ok {
		return "", false
	}
	return e.state, true
}

// Lease gives worker the first job it can run, if any (whatever the job
// needs).
func (q *Queue) Lease(worker string, labels []string) (Lease, bool) {
	return q.LeaseWithin(worker, labels, Resources{})
}

// Offer leases for o: LeaseWithin(o.Worker, o.Labels, o.Capacity).
func (q *Queue) Offer(o Offer) (Lease, bool) { return q.LeaseWithin(o.Worker, o.Labels, o.Capacity) }

// LeaseWithin gives worker the first job it can run whose needs fit
// capacity, if any.
func (q *Queue) LeaseWithin(worker string, labels []string, capacity Resources) (Lease, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.expire()
	have := set(labels)
	var best *entry
	for _, e := range q.items {
		if q.leasable(e, have) && e.Needs.Fits(capacity) && (best == nil || before(e, best)) {
			best = e
		}
	}
	if best == nil {
		return Lease{}, false
	}
	best.state, best.worker, best.expires = Leased, worker, q.clock.Now().Add(q.ttl)
	best.attempt++
	return best.lease(), true
}

func (e *entry) lease() Lease {
	return Lease{ID: e.ID, Attempt: e.attempt, Worker: e.worker, Expires: e.expires}
}

func before(a, b *entry) bool {
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	return a.seq < b.seq
}

func (q *Queue) leasable(e *entry, have map[string]bool) bool {
	if e.state != Pending {
		return false
	}
	if e.Group != "" && q.groups[e.Group].active != e.ID {
		return false
	}
	if e.Untrusted && !have[UntrustedLabel] {
		return false
	}
	return serves(have, e.Labels)
}

func serves(have map[string]bool, need []string) bool {
	if have[AnyLabel] {
		return true
	}
	for _, l := range need {
		if !have[l] {
			return false
		}
	}
	return true
}

// Pending counts the jobs a worker with labels could lease now (demand for
// a pool of such workers).
func (q *Queue) Pending(labels []string) int { return q.PendingWithin(labels, Resources{}) }

// PendingWithin counts the jobs a worker with labels and capacity could
// lease now.
func (q *Queue) PendingWithin(labels []string, capacity Resources) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.expire()
	n := 0
	for _, e := range q.items {
		if q.leasable(e, set(labels)) && e.Needs.Fits(capacity) {
			n++
		}
	}
	return n
}

func set(labels []string) map[string]bool {
	have := map[string]bool{}
	for _, l := range labels {
		have[l] = true
	}
	return have
}

// Heartbeat extends a lease and returns it renewed.
func (q *Queue) Heartbeat(l Lease) (Lease, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	e, err := q.held(l)
	if err != nil {
		return Lease{}, err
	}
	e.expires = q.clock.Now().Add(q.ttl)
	return e.lease(), nil
}

// Holds checks that l is its job's current, unexpired lease (ErrStale,
// ErrNotFound otherwise).
func (q *Queue) Holds(l Lease) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, err := q.held(l)
	return err
}

// Complete marks the leased job done.
func (q *Queue) Complete(l Lease) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	e, err := q.held(l)
	if err != nil {
		return err
	}
	q.finish(e, Done)
	return nil
}

// held returns the job if l is its current, unexpired lease.
func (q *Queue) held(l Lease) (*entry, error) {
	q.expire()
	e, ok := q.items[l.ID]
	if !ok {
		return nil, ErrNotFound
	}
	if e.state != Leased || e.attempt != l.Attempt || e.worker != l.Worker {
		return nil, ErrStale
	}
	return e, nil
}

// Leases are the current leases (who runs what), by worker then job ID.
func (q *Queue) Leases() []Lease {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.expire()
	out := []Lease{}
	for _, e := range q.items {
		if e.state == Leased {
			out = append(out, e.lease())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Worker != out[j].Worker {
			return out[i].Worker < out[j].Worker
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Expire re-queues the jobs whose lease ran out and returns their IDs.
func (q *Queue) Expire() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.expire()
}

func (q *Queue) expire() []string {
	now := q.clock.Now()
	var out []string
	for _, e := range q.items {
		if e.state == Leased && now.After(e.expires) {
			e.state, e.worker = Pending, ""
			out = append(out, e.ID)
		}
	}
	sort.Strings(out)
	return out
}
