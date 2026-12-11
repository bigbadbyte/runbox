package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
	"github.com/bigbadbyte/runbox/spec/inputs"
)

// submit checks the workflow (parse, plan, inputs), stores the run and
// queues it. A run is one queue item: a worker leases it and runs every job
// (QUESTIONS.md Q27). Runs its concurrency group cancels are cancelled.
func (s *Server) submit(w http.ResponseWriter, r *http.Request) error {
	var req SubmitRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	run, item, err := s.newRun(r.Context(), req)
	if err != nil {
		return err
	}
	return s.enqueue(w, r.Context(), run, item)
}

// enqueue stores and queues a new run and replies with it.
func (s *Server) enqueue(w http.ResponseWriter, ctx context.Context, run store.Run, item sched.Item) error {
	if err := s.queueRun(ctx, run, item); err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, runJSON(run))
	return nil
}

// queueRun stores a new run and queues it, cancelling what its concurrency
// group says; a run waiting for approval is only stored.
func (s *Server) queueRun(ctx context.Context, run store.Run, item sched.Item) error {
	if err := s.Store.CreateRun(ctx, run); err != nil {
		return err
	}
	if run.State == store.Waiting {
		return s.stateEvent(ctx, run.ID, store.Waiting)
	}
	return s.push(ctx, item)
}

// push queues a stored run's item, cancelling what its concurrency group says.
func (s *Server) push(ctx context.Context, item sched.Item) error {
	cancelled, err := s.Queue.Enqueue(item)
	if err != nil {
		return err
	}
	for _, id := range cancelled {
		if _, err := s.cancelRun(ctx, id); err != nil && !errors.Is(err, store.ErrTransition) {
			return err
		}
	}
	return s.stateEvent(ctx, item.ID, store.Queued)
}

func (s *Server) newRun(ctx context.Context, req SubmitRequest) (store.Run, sched.Item, error) {
	if req.Workflow == "" {
		return store.Run{}, sched.Item{}, &badRequest{msg: "workflow is required"}
	}
	if err := s.registered(ctx, &req); err != nil {
		return store.Run{}, sched.Item{}, err
	}
	wf, ds := spec.Parse(req.Workflow, []byte(req.Source))
	if ds.HasErrors() {
		return store.Run{}, sched.Item{}, &badRequest{msg: "workflow has errors", details: lines(ds.Errors())}
	}
	p, err := plan.New(wf, req.Jobs...)
	if err != nil {
		return store.Run{}, sched.Item{}, &badRequest{msg: err.Error()}
	}
	in, err := inputs.Resolve(wf, req.Inputs)
	if err != nil {
		return store.Run{}, sched.Item{}, &badRequest{msg: err.Error()}
	}
	return s.planned(ctx, store.Run{Workflow: req.Workflow, Source: []byte(req.Source), Inputs: in, Priority: req.Priority}, p)
}

// planned is a new queued run of plan p: base's ID ("": a new one),
// workflow name, source, typed inputs, priority, RerunOf and trigger
// (Event, Untrusted, Payload), with its jobs, version, concurrency group
// and labels filled in, and its environments' rules applied (guard).
func (s *Server) planned(ctx context.Context, base store.Run, p *plan.Plan) (store.Run, sched.Item, error) {
	item, err := queueItem(p.Workflow, base.Inputs)
	if err != nil {
		return store.Run{}, sched.Item{}, &badRequest{msg: err.Error()}
	}
	sum := sha256.Sum256(base.Source)
	run := store.Run{ID: base.ID, Workflow: base.Workflow, Version: hex.EncodeToString(sum[:]), Source: base.Source,
		Inputs: base.Inputs, State: store.Queued, Created: s.now(), RerunOf: base.RerunOf, Event: base.Event,
		Untrusted: base.Untrusted, Payload: base.Payload}
	if run.ID == "" {
		run.ID = s.newID()
	}
	for _, n := range p.Nodes {
		run.Jobs = append(run.Jobs, store.Job{Name: n.ID(), State: store.Queued, Steps: len(n.Job.Steps)})
	}
	item.ID, item.Priority, item.Labels, item.Untrusted, item.Needs = run.ID, base.Priority, labelsOf(p), run.Untrusted, needsOf(p)
	run.Priority, run.Group, run.CancelInProgress, run.Labels = item.Priority, item.Group, item.CancelInProgress, item.Labels
	run.Needs = item.Needs
	return run, item, s.guard(ctx, &run, p)
}

// labelsOf is the union of the planned jobs' literal runs-on labels (one
// queue item runs them all, QUESTIONS.md Q27/Q28); labels that are
// expressions are left out.
func labelsOf(p *plan.Plan) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range p.Nodes {
		for _, l := range n.Job.RunsOn {
			if l.Expr == nil && l.Value != "" && !seen[l.Value] {
				seen[l.Value] = true
				out = append(out, l.Value)
			}
		}
	}
	slices.Sort(out)
	return out
}

// needsOf is the most any planned job asks of a host in its literal
// resources (one worker runs them all); expressions are left out.
func needsOf(p *plan.Plan) sched.Resources {
	var out sched.Resources
	for _, n := range p.Nodes {
		r := n.Job.Ext.Resources
		if r == nil {
			continue
		}
		out = out.Max(sched.Resources{CPUs: literal(r.CPUs), MemoryMB: int64(literal(r.MemoryMB)), DiskMB: int64(literal(r.DiskMB))})
	}
	return out
}

func literal(n *spec.Number) float64 {
	if n == nil || n.Expr != nil {
		return 0
	}
	return n.Value
}

// queueItem fills the workflow's concurrency group (it may use inputs).
func queueItem(wf *spec.Workflow, in map[string]any) (sched.Item, error) {
	if wf.Concurrency == nil {
		return sched.Item{}, nil
	}
	env := &expr.Env{Contexts: map[string]any{"inputs": in, "github": map[string]any{"workflow": wf.Name.Value}}}
	group, err := evalText(wf.Concurrency.Group, env)
	if err != nil {
		return sched.Item{}, err
	}
	cancel := wf.Concurrency.CancelInProgress.Value
	if t := wf.Concurrency.CancelInProgress.Expr; t != nil {
		v, err := expr.EvalTemplate(t, env)
		if err != nil {
			return sched.Item{}, err
		}
		cancel = expr.Truthy(v)
	}
	return sched.Item{Group: group, CancelInProgress: cancel}, nil
}

func evalText(s spec.String, env *expr.Env) (string, error) {
	if s.Expr == nil {
		return s.Value, nil
	}
	v, err := expr.EvalTemplate(s.Expr, env)
	if err != nil {
		return "", err
	}
	return expr.ToString(v), nil
}

func lines(ds spec.Diagnostics) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.String()
	}
	return out
}

// cancelRun ends a run that isn't final (store.ErrTransition otherwise) and
// drops it from the queue; its unfinished jobs are cancelled too.
func (s *Server) cancelRun(ctx context.Context, id string) (store.Run, error) {
	now := s.now()
	held := false // a waiting run isn't queued
	run, err := s.Store.UpdateRun(ctx, id, func(r *store.Run) error {
		if err := store.Move(r.State, store.Cancelled); err != nil {
			return err
		}
		held = r.State == store.Waiting
		r.State, r.Finished = store.Cancelled, now
		for i := range r.Jobs {
			if !r.Jobs[i].State.Final() {
				r.Jobs[i].State, r.Jobs[i].Finished = store.Cancelled, now
			}
		}
		return nil
	})
	if err != nil {
		return store.Run{}, err
	}
	if err := s.Queue.Cancel(id); err != nil && !errors.Is(err, sched.ErrFinished) && !(held && errors.Is(err, sched.ErrNotFound)) {
		return store.Run{}, err
	}
	return run, s.stateEvent(ctx, id, store.Cancelled)
}

// stateEvent logs a run's state change.
func (s *Server) stateEvent(ctx context.Context, id string, st store.State) error {
	_, err := s.Store.AppendEvents(ctx, id, store.Event{At: s.now(), Type: "state", Data: []byte(`{"state":"` + string(st) + `"}`)})
	return err
}
