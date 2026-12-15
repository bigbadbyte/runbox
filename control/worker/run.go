package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

// execute plans the run's jobs and runs them.
func (w *Worker) execute(ctx context.Context, l sched.Lease, run store.Run, dir string) (*exec.Report, error) {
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
	vals, err := w.Ledger.Values(ctx, l)
	if err != nil {
		return nil, fmt.Errorf("vars and secrets: %w", err)
	}
	gh, err := githubContext(run, wf, dir)
	if err != nil {
		return nil, err
	}
	rec := &recorder{w: w, ctx: context.WithoutCancel(ctx), lease: l} // a cancelled run's last events count too
	job := Job{Run: run, Workdir: dir, Events: rec.event, Secrets: vals.Secrets}
	if w.Artifacts != nil {
		job.Artifacts = leaseArtifacts{a: w.Artifacts, l: l}
	}
	runner, err := w.Runner(job)
	if err != nil {
		return nil, err
	}
	ctxs := map[string]any{"inputs": orEmpty(run.Inputs), "vars": anyMap(vals.Vars), "runbox": map[string]any{"workflow": run.Workflow,
		"workspace": dir}, "github": gh}
	rep := exec.Run(ctx, p, exec.Config{Runner: runner, Contexts: ctxs, Jobs: jobValues(run, vals)})
	return rep, rec.err()
}

// jobValues are the values of the run's jobs in an environment (RFC 007):
// its vars and secrets instead of the run's; a job its environment
// refused fails.
func jobValues(run store.Run, vals ledger.Values) map[string]exec.JobValues {
	out := map[string]exec.JobValues{}
	for _, j := range run.Jobs {
		if j.Refused != "" {
			out[j.Name] = exec.JobValues{Refuse: fmt.Errorf("environment %s: %s", j.Environment, j.Refused)}
			continue
		}
		if ev, ok := vals.Environments[j.Environment]; ok && j.Environment != "" {
			out[j.Name] = exec.JobValues{Contexts: map[string]any{"vars": anyMap(ev.Vars)}, Secrets: orNone(ev.Secrets)}
		}
	}
	return out
}

// orNone is m, never nil (nil secrets would mean "the run's").
func orNone(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// githubContext is the run's github context: its trigger's payload, then
// what the worker sets (the payload can't override those).
func githubContext(run store.Run, wf *spec.Workflow, dir string) (map[string]any, error) {
	gh := map[string]any{"event": map[string]any{}}
	if len(run.Payload) > 0 {
		if err := json.Unmarshal(run.Payload, &gh); err != nil {
			return nil, fmt.Errorf("trigger payload: %w", err)
		}
	}
	event := run.Event
	if event == "" {
		event = "workflow_dispatch"
	}
	for k, v := range map[string]any{"event_name": event, "workspace": dir, "run_id": run.ID, "workflow": wf.Name.Value} {
		gh[k] = v
	}
	return gh, nil
}

func anyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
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

// end is a run's end from its report. A failed job whose failures are all
// timeouts ends timed-out; so does a failed run whose failed jobs all did.
// Error names the timed-out jobs and the errors runners gave (a sandbox
// that could not start, …), which no step's log holds.
func end(rep *exec.Report) ledger.End {
	e := ledger.End{State: results[rep.Result], Jobs: map[string]store.State{}}
	var late, why []string
	failed := 0
	for _, jr := range rep.Jobs {
		e.Jobs[jr.ID] = results[jr.Result]
		if jr.Result != exec.Failure {
			continue
		}
		failed++
		why = append(why, jobErrors(jr)...)
		if timedOut(jr) {
			e.Jobs[jr.ID] = store.TimedOut
			late = append(late, jr.ID)
		}
	}
	if len(late) > 0 {
		why = append([]string{"timeout-minutes: " + strings.Join(late, ", ")}, why...)
		if len(late) == failed {
			e.State = store.TimedOut
		}
	}
	e.Error = strings.Join(why, "; ")
	return e
}

// jobErrors are a failed job's errors other than timeouts, "<name>: <err>".
func jobErrors(jr *exec.JobReport) []string {
	var out []string
	if jr.Err != nil {
		out = append(out, jr.ID+": "+jr.Err.Error())
	}
	for _, in := range jr.Instances {
		if in.Err != nil && !errors.Is(in.Err, exec.ErrTimeout) {
			out = append(out, in.Name+": "+in.Err.Error())
		}
	}
	return out
}

// timedOut: every failed instance of the job ran past its timeout.
func timedOut(jr *exec.JobReport) bool {
	n := 0
	for _, in := range jr.Instances {
		if in.Result != exec.Failure {
			continue
		}
		if !errors.Is(in.Err, exec.ErrTimeout) {
			return false
		}
		n++
	}
	return n > 0
}

// recorder records a run's agent events. The first error is kept; the run
// goes on.
type recorder struct {
	w     *Worker
	ctx   context.Context
	lease sched.Lease
	mu    sync.Mutex
	first error
}

func (r *recorder) event(instance string, e agent.Event) {
	data, _ := json.Marshal(e)
	err := r.w.Ledger.Record(r.ctx, r.lease, ledger.Record{Job: instance, At: e.Time, Type: e.Type, Data: data})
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
