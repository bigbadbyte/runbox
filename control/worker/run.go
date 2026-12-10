package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

// start moves the run to running (store.ErrTransition: it was cancelled).
// A run whose earlier lease was lost is running already: it runs again
// from the start, its jobs reset.
func (w *Worker) start(ctx context.Context, id string) (store.Run, error) {
	run, err := w.Store.UpdateRun(ctx, id, func(r *store.Run) error {
		if r.State == store.Running {
			for i := range r.Jobs {
				r.Jobs[i] = store.Job{Name: r.Jobs[i].Name, State: store.Queued, Steps: r.Jobs[i].Steps}
			}
			return nil
		}
		if err := reach(r.State, store.Running); err != nil {
			return err
		}
		r.State = store.Running
		return nil
	})
	if err != nil {
		return run, err
	}
	return run, w.stateEvent(ctx, id, "", store.Running)
}

// via is the way a state goes on to a later one (Queued → Assigned →
// Running), so a job that fails before its first step still ends right.
var via = map[store.State]store.State{store.Queued: store.Assigned, store.Assigned: store.Running}

// reach checks that from can get to `to`, directly or via the states before.
func reach(from, to store.State) error {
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

// execute plans the run's jobs and runs them.
func (w *Worker) execute(ctx context.Context, run store.Run, dir string) (*exec.Report, error) {
	wf, ds := spec.Parse(run.Workflow, run.Source)
	if ds.HasErrors() {
		return nil, fmt.Errorf("workflow: %s", ds.Errors())
	}
	names := make([]string, len(run.Jobs))
	for i, j := range run.Jobs {
		names[i] = j.Name
	}
	p, err := plan.New(wf, names...)
	if err != nil {
		return nil, err
	}
	rec := &recorder{w: w, ctx: context.WithoutCancel(ctx), run: run.ID} // a cancelled run's last events count too
	runner, err := w.Runner(Job{Run: run, Workdir: dir, Events: rec.event})
	if err != nil {
		return nil, err
	}
	ctxs := map[string]any{"inputs": orEmpty(run.Inputs), "vars": map[string]any{}, "runbox": map[string]any{"workflow": run.Workflow,
		"workspace": dir}, "github": map[string]any{"event_name": "workflow_dispatch", "workspace": dir, "run_id": run.ID,
		"workflow": wf.Name.Value, "event": map[string]any{}}}
	rep := exec.Run(ctx, p, exec.Config{Runner: runner, Contexts: ctxs})
	return rep, rec.err()
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// results map exec results to job and run states.
var results = map[exec.Result]store.State{exec.Success: store.Succeeded, exec.Failure: store.Failed,
	exec.Cancelled: store.Cancelled, exec.Skipped: store.Skipped}

// finish stores the jobs' and the run's ends. A run cancelled meanwhile
// keeps its cancelled state.
func (w *Worker) finish(ctx context.Context, id string, rep *exec.Report) error {
	now := w.now()
	end := results[rep.Result]
	_, err := w.Store.UpdateRun(ctx, id, func(r *store.Run) error {
		if r.State != store.Running {
			return store.ErrTransition
		}
		for i := range r.Jobs {
			jr := rep.Job(r.Jobs[i].Name)
			if jr == nil || r.Jobs[i].State.Final() {
				continue
			}
			to := results[jr.Result]
			if reach(r.Jobs[i].State, to) == nil {
				r.Jobs[i].State, r.Jobs[i].Finished = to, now
			}
		}
		r.State, r.Finished = end, now
		return nil
	})
	if err == store.ErrTransition {
		return nil
	}
	if err != nil {
		return err
	}
	return w.stateEvent(ctx, id, "", end)
}

// fail ends a run that couldn't run (bad workflow, no runner, no disk).
func (w *Worker) fail(ctx context.Context, l sched.Lease, run store.Run, cause error) error {
	now := w.now()
	_, err := w.Store.UpdateRun(ctx, run.ID, func(r *store.Run) error {
		if r.State != store.Running {
			return store.ErrTransition
		}
		r.State, r.Finished = store.Failed, now
		for i := range r.Jobs {
			if !r.Jobs[i].State.Final() {
				r.Jobs[i].State, r.Jobs[i].Finished = store.Cancelled, now
			}
		}
		return nil
	})
	if err != nil && err != store.ErrTransition {
		return err
	}
	data, _ := json.Marshal(map[string]string{"state": string(store.Failed), "error": cause.Error()})
	if _, err := w.Store.AppendEvents(ctx, run.ID, store.Event{At: now, Type: "state", Data: data}); err != nil {
		return err
	}
	if err := w.done(l); err != nil {
		return err
	}
	return fmt.Errorf("worker: run %s: %w", run.ID, cause)
}

func (w *Worker) stateEvent(ctx context.Context, id, job string, st store.State) error {
	data, _ := json.Marshal(map[string]string{"state": string(st)})
	_, err := w.Store.AppendEvents(ctx, id, store.Event{At: w.now(), Job: job, Type: "state", Data: data})
	return err
}

// recorder writes a run's agent events to the store and keeps its jobs'
// state and progress (finished steps) current. The first store error is
// kept; the run goes on.
type recorder struct {
	w     *Worker
	ctx   context.Context
	run   string
	mu    sync.Mutex
	first error
}

func (r *recorder) event(instance string, e agent.Event) {
	job, _, _ := strings.Cut(instance, " (") // "build (1.24, linux)": a matrix instance of build
	data, _ := json.Marshal(e)
	_, err := r.w.Store.AppendEvents(r.ctx, r.run, store.Event{At: e.Time, Job: instance, Type: e.Type, Data: data})
	if err == nil && (e.Type == agent.EvStepStart || e.Type == agent.EvStepEnd) {
		_, err = r.w.Store.UpdateRun(r.ctx, r.run, func(run *store.Run) error {
			progress(run, job, e, r.w.now())
			return nil
		})
	}
	if err != nil {
		r.mu.Lock()
		if r.first == nil {
			r.first = err
		}
		r.mu.Unlock()
	}
}

func (r *recorder) err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.first != nil {
		return fmt.Errorf("events: %w", r.first)
	}
	return nil
}

// progress: a job runs from its first step; each finished step counts
// (matrix instances share the count, capped at the step total).
func progress(run *store.Run, job string, e agent.Event, now time.Time) {
	for i := range run.Jobs {
		j := &run.Jobs[i]
		if j.Name != job || j.State.Final() {
			continue
		}
		if e.Type == agent.EvStepStart && j.State != store.Running && reach(j.State, store.Running) == nil {
			j.State, j.Started = store.Running, now
		}
		if e.Type == agent.EvStepEnd && j.Done < j.Steps {
			j.Done++
		}
	}
}
