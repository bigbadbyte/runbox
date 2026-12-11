// Package ledger is what a worker does with the queue and the store for
// the run it holds (RFC 005 slice 5): lease it, start it, record its events
// with the jobs' progress, finish it. Local does it on a store and queue in
// process; the API's worker endpoints use Local too, so a remote worker
// (control/client) keeps the same rules. Every write needs the run's
// current lease (fencing): a worker whose lease was lost or cancelled can
// change nothing.
package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

// Record is one event of a run: an agent/v1 event of a job instance.
type Record struct {
	Job  string // the job instance, e.g. "build (1.24, linux)"
	At   time.Time
	Type string
	Data []byte // JSON
}

// End is how a run ended. Jobs maps job names to their ends; jobs not in
// it that haven't ended are cancelled. Error says why a run failed before
// its jobs could run.
type End struct {
	State store.State
	Jobs  map[string]store.State
	Error string
}

// Event types that move a job's progress.
const (
	stepStart = "step-start"
	stepEnd   = "step-end"
)

// Local keeps a ledger in a store and a queue.
type Local struct {
	Store store.Store
	Queue *sched.Queue
	Now   func() time.Time // nil: time.Now
	// Vars and Secrets are the runs' variables and secrets (nil: none).
	Vars, Secrets kv.Store
}

func (s Local) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Lease leases a run for o's worker, if one is queued for its labels and
// fits its capacity.
func (s Local) Lease(_ context.Context, o sched.Offer) (sched.Lease, bool, error) {
	l, ok := s.Queue.Offer(o)
	return l, ok, nil
}

// Heartbeat renews a lease.
func (s Local) Heartbeat(_ context.Context, l sched.Lease) (sched.Lease, error) {
	return s.Queue.Heartbeat(l)
}

// Complete ends a lease's queue item.
func (s Local) Complete(_ context.Context, l sched.Lease) error { return s.Queue.Complete(l) }

// Start moves the run to running (store.ErrTransition: it has ended, e.g.
// cancelled). A run whose earlier lease was lost is running already: it
// runs again from the start, its jobs reset.
func (s Local) Start(ctx context.Context, l sched.Lease) (store.Run, error) {
	if err := s.Queue.Holds(l); err != nil {
		return store.Run{}, err
	}
	run, err := s.Store.UpdateRun(ctx, l.ID, func(r *store.Run) error {
		if r.State == store.Running {
			for i := range r.Jobs {
				j := r.Jobs[i]
				r.Jobs[i] = store.Job{Name: j.Name, State: store.Queued, Steps: j.Steps, Environment: j.Environment, Refused: j.Refused}
			}
			return nil
		}
		if err := Reach(r.State, store.Running); err != nil {
			return err
		}
		r.State = store.Running
		return nil
	})
	if err != nil {
		return run, err
	}
	return run, s.stateEvent(ctx, l.ID, "", store.Running)
}

// State is the run's state (a worker stops a cancelled run).
func (s Local) State(ctx context.Context, l sched.Lease) (store.State, error) {
	r, err := s.Store.GetRun(ctx, l.ID)
	return r.State, err
}

// Record stores events and moves the jobs' progress: a job runs from its
// first step; each finished step counts (matrix instances share the count,
// capped at the step total).
func (s Local) Record(ctx context.Context, l sched.Lease, recs ...Record) error {
	if err := s.Queue.Holds(l); err != nil && !s.cancelled(l, err) {
		return err
	}
	evs := make([]store.Event, len(recs))
	moves := false
	for i, r := range recs {
		evs[i] = store.Event{At: r.At, Job: r.Job, Type: r.Type, Data: r.Data}
		moves = moves || r.Type == stepStart || r.Type == stepEnd
	}
	if _, err := s.Store.AppendEvents(ctx, l.ID, evs...); err != nil || !moves {
		return err
	}
	now := s.now()
	_, err := s.Store.UpdateRun(ctx, l.ID, func(run *store.Run) error {
		for _, r := range recs {
			progress(run, r, now)
		}
		return nil
	})
	return err
}

// cancelled: a lease went stale because its run was cancelled. Its worker
// may still log the run's last lines (the run is over: nothing else runs it).
func (s Local) cancelled(l sched.Lease, err error) bool {
	st, _ := s.Queue.State(l.ID)
	return errors.Is(err, sched.ErrStale) && st == sched.Cancelled
}

func progress(run *store.Run, r Record, now time.Time) {
	job := JobOf(r.Job)
	for i := range run.Jobs {
		j := &run.Jobs[i]
		if j.Name != job || j.State.Final() {
			continue
		}
		if r.Type == stepStart && j.State != store.Running && Reach(j.State, store.Running) == nil {
			j.State, j.Started = store.Running, now
		}
		if r.Type == stepEnd && j.Done < j.Steps && !hook(r.Data) {
			j.Done++
		}
	}
}

// hook: an event of an action's pre or post (not one of the job's steps).
func hook(data []byte) bool {
	var e struct {
		Phase string `json:"phase"`
	}
	return json.Unmarshal(data, &e) == nil && e.Phase != ""
}

// Finish stores the run's end and logs it. A run that isn't running any
// more (cancelled meanwhile) keeps its state: Finish does nothing.
func (s Local) Finish(ctx context.Context, l sched.Lease, e End) error {
	if err := s.Queue.Holds(l); s.cancelled(l, err) {
		return nil // cancelled meanwhile: it stays cancelled
	} else if err != nil {
		return err
	}
	if !e.State.Final() {
		return store.ErrTransition
	}
	now := s.now()
	_, err := s.Store.UpdateRun(ctx, l.ID, func(r *store.Run) error {
		if r.State != store.Running {
			return store.ErrTransition
		}
		for i := range r.Jobs {
			if j := &r.Jobs[i]; !j.State.Final() {
				j.State, j.Finished = jobEnd(j.State, e.Jobs[j.Name]), now
			}
		}
		r.State, r.Finished = e.State, now
		return nil
	})
	if err == store.ErrTransition {
		return nil
	}
	if err != nil {
		return err
	}
	return s.stateEvent(ctx, l.ID, e.Error, e.State)
}

// jobEnd is where a job goes when its run ends: to its reported end if it
// can, else cancelled.
func jobEnd(from, to store.State) store.State {
	if to != "" && Reach(from, to) == nil {
		return to
	}
	return store.Cancelled
}

func (s Local) stateEvent(ctx context.Context, id, cause string, st store.State) error {
	data, _ := json.Marshal(struct {
		State store.State `json:"state"`
		Error string      `json:"error,omitempty"`
	}{st, cause})
	_, err := s.Store.AppendEvents(ctx, id, store.Event{At: s.now(), Type: "state", Data: data})
	return err
}

// via is the way a state goes on to a later one (Queued → Assigned →
// Running), so a job that fails before its first step still ends right.
var via = map[store.State]store.State{store.Queued: store.Assigned, store.Assigned: store.Running}

// Reach checks that from can get to `to`, directly or via the states before.
func Reach(from, to store.State) error {
	for {
		if store.Move(from, to) == nil {
			return nil
		}
		next, ok := via[from]
		if !ok {
			return store.Move(from, to)
		}
		from = next
	}
}

// JobOf is the job of an instance name: "build (1.24, linux)" → "build".
func JobOf(instance string) string {
	job, _, _ := strings.Cut(instance, " (")
	return job
}
