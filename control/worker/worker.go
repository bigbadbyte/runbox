// Package worker runs the control plane's queued runs (RFC 005 slices 4,
// 5): it leases a run, runs every job with run/exec through a runner,
// records job progress and agent events, and heartbeats the lease. A run
// cancelled through the API is stopped; a lost lease (another worker may
// have it now) stops the run without a final state. One queue item is one
// run (QUESTIONS.md Q27).
//
// The worker talks to the control plane through two ports: Queue (leases)
// and Ledger (the held run). ledger.Local implements both in process;
// control/client implements them over the API for remote workers.
package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

// Queue hands out and keeps leases.
type Queue interface {
	Lease(ctx context.Context, o sched.Offer) (sched.Lease, bool, error)
	Heartbeat(ctx context.Context, l sched.Lease) (sched.Lease, error)
	Complete(ctx context.Context, l sched.Lease) error
}

// Ledger is what a worker writes about the run it holds; every call needs
// the run's current lease.
type Ledger interface {
	Start(ctx context.Context, l sched.Lease) (store.Run, error)
	State(ctx context.Context, l sched.Lease) (store.State, error)
	Record(ctx context.Context, l sched.Lease, recs ...ledger.Record) error
	Finish(ctx context.Context, l sched.Lease, e ledger.End) error
	// Values are the run's vars and the secrets its jobs may see.
	Values(ctx context.Context, l sched.Lease) (ledger.Values, error)
}

// Job is what a runner factory gets for one run.
type Job struct {
	Run     store.Run
	Workdir string // a fresh directory for this run, removed afterwards
	Events  func(instance string, e agent.Event)
	// Secrets the run's jobs may see (each job only its declared ones).
	Secrets map[string]string
	// Artifacts keep this run's artifacts, as run Run.ID (nil: the worker
	// has no artifact store).
	Artifacts rstore.Artifacts
}

// RunnerFactory builds the exec.Runner of a run (run/local, hubrun, …).
type RunnerFactory func(j Job) (exec.Runner, error)

// Worker leases and runs runs.
type Worker struct {
	Name   string
	Labels []string
	// Capacity is what this worker's host can admit per run (zero: any).
	Capacity  sched.Resources
	Queue     Queue
	Ledger    Ledger
	Runner    RunnerFactory
	Artifacts Artifacts        // the runs' artifacts (nil: none)
	Dir       string           // where run workspaces go ("": os.TempDir())
	Heartbeat time.Duration    // lease renewal and cancel check (0: 10s)
	Poll      time.Duration    // Serve's wait when the queue is empty (0: 1s)
	Now       func() time.Time // nil: time.Now
	// RunTimeout stops a run that runs longer and ends it timed-out
	// (0: no limit beyond its jobs' timeout-minutes).
	RunTimeout time.Duration
}

// errRunTimeout: the run ran past Worker.RunTimeout.
var errRunTimeout = errors.New("worker: run timed out")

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

// Serve runs runs until ctx is done; errors of single runs (and of leasing)
// are passed to report (nil: dropped) and don't stop it.
func (w *Worker) Serve(ctx context.Context, report func(error)) {
	poll := orDefault(w.Poll, time.Second)
	for ctx.Err() == nil {
		ran, err := w.Once(ctx)
		if err != nil && report != nil && ctx.Err() == nil {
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
// worker (or couldn't be asked).
func (w *Worker) Once(ctx context.Context) (bool, error) {
	l, ok, err := w.Queue.Lease(ctx, sched.Offer{Worker: w.Name, Labels: w.Labels, Capacity: w.Capacity})
	if err != nil {
		return false, fmt.Errorf("worker: lease: %w", err)
	}
	if !ok {
		return false, nil
	}
	return true, w.handle(ctx, l)
}

// workspace makes a run's workspace under Dir, making Dir (0700) first if
// it is missing.
func (w *Worker) workspace() (string, error) {
	if w.Dir != "" {
		if err := os.MkdirAll(w.Dir, 0o700); err != nil {
			return "", err
		}
	}
	return os.MkdirTemp(w.Dir, "run-")
}

// handle runs a leased run to its end.
func (w *Worker) handle(ctx context.Context, l sched.Lease) error {
	run, err := w.Ledger.Start(ctx, l)
	if errors.Is(err, store.ErrTransition) {
		return w.done(ctx, l) // cancelled before it started
	}
	if err != nil {
		return fmt.Errorf("worker: run %s: %w", l.ID, err)
	}
	dir, err := w.workspace()
	if err != nil {
		return w.fail(ctx, l, err)
	}
	defer os.RemoveAll(dir)
	rctx, stop := w.runContext(ctx)
	defer stop()
	lost := make(chan struct{})
	go w.watch(rctx, l, stop, lost)
	rep, err := w.execute(rctx, l, run, dir)
	late := errors.Is(context.Cause(rctx), errRunTimeout)
	stop()
	if ctx.Err() != nil {
		return nil // shutting down: the lease runs out and another worker runs it
	}
	select {
	case <-lost:
		if st, gerr := w.Ledger.State(ctx, l); gerr == nil && st == store.Cancelled {
			return nil // cancelled through the API, which ended the queue item
		}
		return fmt.Errorf("worker: run %s: lease lost", l.ID)
	default:
	}
	if err != nil {
		return w.fail(ctx, l, err)
	}
	e := end(rep)
	if late {
		e.State, e.Error = store.TimedOut, fmt.Sprintf("run timeout %s", w.RunTimeout)
	}
	if err := w.Ledger.Finish(ctx, l, e); err != nil {
		return fmt.Errorf("worker: run %s: %w", l.ID, err)
	}
	return w.done(ctx, l)
}

// runContext is a run's context: cancelled by stop, and by RunTimeout if
// set (cause errRunTimeout).
func (w *Worker) runContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if w.RunTimeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeoutCause(ctx, w.RunTimeout, errRunTimeout)
}

// done completes the lease; a run cancelled meanwhile has none to complete.
func (w *Worker) done(ctx context.Context, l sched.Lease) error {
	if err := w.Queue.Complete(ctx, l); err != nil && !errors.Is(err, sched.ErrStale) && !errors.Is(err, sched.ErrNotFound) {
		return err
	}
	return nil
}

// fail ends a run that couldn't run (bad workflow, no runner, no disk).
func (w *Worker) fail(ctx context.Context, l sched.Lease, cause error) error {
	if err := w.Ledger.Finish(ctx, l, ledger.End{State: store.Failed, Error: cause.Error()}); err != nil {
		return err
	}
	if err := w.done(ctx, l); err != nil {
		return err
	}
	return fmt.Errorf("worker: run %s: %w", l.ID, cause)
}

// watch heartbeats the lease and stops the run when it is cancelled or the
// lease is lost.
func (w *Worker) watch(ctx context.Context, l sched.Lease, stop func(), lost chan<- struct{}) {
	t := time.NewTicker(orDefault(w.Heartbeat, 10*time.Second))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if st, err := w.Ledger.State(ctx, l); err == nil && st == store.Cancelled {
			stop()
			return
		}
		next, err := w.Queue.Heartbeat(ctx, l)
		if err == nil {
			l = next
			continue
		}
		if ctx.Err() == nil && w.lostBy(l, err) {
			close(lost)
			stop()
			return
		}
	}
}

// lostBy: a heartbeat error means the lease is gone if the queue says so,
// or if it couldn't be renewed before it ran out (a remote queue may be
// unreachable for a while).
func (w *Worker) lostBy(l sched.Lease, err error) bool {
	return errors.Is(err, sched.ErrStale) || errors.Is(err, sched.ErrNotFound) || !w.now().Before(l.Expires)
}
