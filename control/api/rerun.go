package api

import (
	"net/http"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

// rerun queues a finished run again as a new run (RFC 009 slice 2). An
// empty body re-runs every job.
func (s *Server) rerun(w http.ResponseWriter, r *http.Request) error {
	var req RerunRequest
	if r.ContentLength != 0 {
		if err := decode(w, r, &req); err != nil {
			return err
		}
	}
	old, err := s.Store.GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if !old.State.Final() {
		return store.ErrTransition
	}
	p, err := rerunPlan(old, req.Failed)
	if err != nil {
		return err
	}
	run, item, err := s.planned(r.Context(), store.Run{Workflow: old.Workflow, Source: old.Source, Inputs: old.Inputs, Priority: old.Priority,
		RerunOf: old.ID, Event: old.Event, Untrusted: old.Untrusted, Payload: old.Payload}, p)
	if err != nil {
		return err
	}
	return s.enqueue(w, r.Context(), run, item)
}

// rerunPlan plans old's workflow again: all of it, or (failed) the jobs
// that didn't succeed and what they need (QUESTIONS.md Q30).
func rerunPlan(old store.Run, failed bool) (*plan.Plan, error) {
	wf, ds := spec.Parse(old.Workflow, old.Source)
	if ds.HasErrors() {
		return nil, &badRequest{msg: "workflow has errors", details: lines(ds.Errors())}
	}
	var jobs []string
	for _, j := range old.Jobs {
		if !failed || j.State != store.Succeeded {
			jobs = append(jobs, j.Name)
		}
	}
	if len(jobs) == 0 {
		return nil, &badRequest{msg: "no job to re-run: every job succeeded"}
	}
	p, err := plan.New(wf, jobs...)
	if err != nil {
		return nil, &badRequest{msg: err.Error()}
	}
	return p, nil
}
