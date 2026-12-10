// Package worker runs the control plane's queued runs (RFC 005 slice 4):
// it leases a run, runs every job with run/exec through a runner, writes
// job state, progress and agent events to the store, and heartbeats the
// lease. A run cancelled in the store (API cancel) is stopped; a lost lease
// (another worker may have it now) stops the run without a final state.
// One queue item is one run (QUESTIONS.md Q27).
package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
)

// Queue is what the worker needs of the queue (*sched.Queue in process; a
// remote client later).
type Queue interface {
	Lease(worker string, labels []string) (sched.Lease, bool)
	Heartbeat(l sched.Lease) (sched.Lease, error)
	Complete(l sched.Lease) error
}

// Job is what a runner factory gets for one run.
type Job struct {
	Run     store.Run
	Workdir string // a fresh directory for this run, removed afterwards
	Events  func(instance string, e agent.Event)
}

// RunnerFactory builds the exec.Runner of a run (run/local, hubrun, …).
type RunnerFactory func(j Job) (exec.Runner, error)

// Worker leases and runs runs.
type Worker struct {
	Name      string
	Labels    []string
	Queue     Queue
	Store     store.Store
	Runner    RunnerFactory
	Dir       string           // where run workspaces go ("": os.TempDir())
	Heartbeat time.Duration    // lease renewal and cancel check (0: 10s)
	Poll      time.Duration    // Serve's wait when the queue is empty (0: 1s)
	Now       func() time.Time // nil: time.Now
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Serve runs runs until ctx is done; errors of single runs are passed to
// report (nil: dropped) and don't stop it.
func (w *Worker) Serve(ctx context.Context, report func(error)) {
	poll := orDefault(w.Poll, time.Second)
	for ctx.Err() == nil {
		ran, err := w.Once(ctx)
		if err != nil && report != nil {
			report(err)
		}
		if ran {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(poll):
		}
	}
}

// Once leases one run and runs it; false if the queue had none for this
// worker.
func (w *Worker) Once(ctx context.Context) (bool, error) {
	l, ok := w.Queue.Lease(w.Name, w.Labels)
	if !ok {
		return false, nil
	}
	return true, w.handle(ctx, l)
}

// handle runs a leased run to its end.
func (w *Worker) handle(ctx context.Context, l sched.Lease) error {
	run, err := w.start(ctx, l.ID)
	if errors.Is(err, store.ErrTransition) {
		return w.done(l) // cancelled before it started
	}
	if err != nil {
		return fmt.Errorf("worker: run %s: %w", l.ID, err)
	}
	dir, err := os.MkdirTemp(w.Dir, "run-")
	if err != nil {
		return w.fail(ctx, l, run, err)
	}
	defer os.RemoveAll(dir)
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	lost := make(chan struct{})
	go w.watch(rctx, l, stop, lost)
	rep, err := w.execute(rctx, run, dir)
	stop()
	if ctx.Err() != nil {
		return nil // shutting down: the lease runs out and another worker runs it
	}
	select {
	case <-lost:
		if r, gerr := w.Store.GetRun(ctx, l.ID); gerr == nil && r.State == store.Cancelled {
			return nil // cancelled through the API, which ended the queue item
		}
		return fmt.Errorf("worker: run %s: lease lost", l.ID)
	default:
	}
	if err != nil {
		return w.fail(ctx, l, run, err)
	}
	if err := w.finish(ctx, run.ID, rep); err != nil {
		return fmt.Errorf("worker: run %s: %w", l.ID, err)
	}
	return w.done(l)
}

// done completes the lease; a run cancelled meanwhile has none to complete.
func (w *Worker) done(l sched.Lease) error {
	if err := w.Queue.Complete(l); err != nil && !errors.Is(err, sched.ErrStale) && !errors.Is(err, sched.ErrNotFound) {
		return err
	}
	return nil
}

// watch heartbeats the lease and stops the run when it is cancelled in the
// store or the lease is lost.
func (w *Worker) watch(ctx context.Context, l sched.Lease, stop func(), lost chan<- struct{}) {
	t := time.NewTicker(orDefault(w.Heartbeat, 10*time.Second))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if r, err := w.Store.GetRun(ctx, l.ID); err == nil && r.State == store.Cancelled {
			stop()
			return
		}
		var err error
		if l, err = w.Queue.Heartbeat(l); err != nil {
			close(lost)
			stop()
			return
		}
	}
}
