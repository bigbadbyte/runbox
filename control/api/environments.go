package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// ErrNotReviewer: the caller may not approve or reject the run.
var ErrNotReviewer = errors.New("api: not a reviewer of the run's environments")

// guard applies the environments' rules to a planned run (RFC 007): it
// names each job's environment, refuses jobs whose environment doesn't
// allow the run's ref, and holds the run (store.Waiting) if an environment
// it uses wants approval. A name that can't be worked out refuses the job.
func (s *Server) guard(ctx context.Context, run *store.Run, p *plan.Plan) error {
	gh := queueGithub(*run, p)
	for i, n := range p.Nodes {
		if n.Job.Environment == nil {
			continue
		}
		job := &run.Jobs[i]
		name, err := evalText(n.Job.Environment.Name, &expr.Env{Contexts: map[string]any{"github": gh, "inputs": run.Inputs}})
		if err != nil {
			job.Refused = "environment name: " + err.Error()
			continue
		}
		if job.Environment = name; name == "" {
			continue
		}
		if err := s.protect(ctx, run, job, gh); err != nil {
			return err
		}
	}
	return nil
}

// protect checks job's environment rules against run.
func (s *Server) protect(ctx context.Context, run *store.Run, job *store.Job, gh map[string]any) error {
	if s.Environments == nil {
		return nil
	}
	rules, err := s.Environments.Get(ctx, job.Environment)
	if err != nil {
		return err
	}
	ref, _ := gh["ref"].(string)
	switch {
	case !rules.Allows(ref):
		job.Refused = "ref " + quoteOr(ref, "(none)") + " may not use it"
	case rules.NeedsReview():
		run.State = store.Waiting
	}
	return nil
}

func quoteOr(s, none string) string {
	if s == "" {
		return none
	}
	return `"` + s + `"`
}

// queueGithub is the github context known when a run is queued: its
// trigger's payload and the names the worker sets later too.
func queueGithub(run store.Run, p *plan.Plan) map[string]any {
	gh := map[string]any{}
	_ = json.Unmarshal(run.Payload, &gh) // a bad payload fails the run on the worker
	event := run.Event
	if event == "" {
		event = "workflow_dispatch"
	}
	gh["event_name"], gh["run_id"], gh["workflow"] = event, run.ID, p.Workflow.Name.Value
	return gh
}

// approve lets a run that waits for its environments' reviewers go on.
func (s *Server) approve(w http.ResponseWriter, r *http.Request) error {
	run, err := s.review(r.Context(), r.PathValue("id"), store.Queued)
	if err != nil {
		return err
	}
	if err := s.push(r.Context(), itemOf(run)); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, runJSON(run))
	return nil
}

// reject ends a waiting run: it and its jobs fail.
func (s *Server) reject(w http.ResponseWriter, r *http.Request) error {
	run, err := s.review(r.Context(), r.PathValue("id"), store.Failed)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, runJSON(run))
	return s.stateEvent(r.Context(), run.ID, store.Failed)
}

// review moves a waiting run to `to` if the caller reviews every
// environment it waits for (an admin reviews all).
func (s *Server) review(ctx context.Context, id string, to store.State) (store.Run, error) {
	old, err := s.Store.GetRun(ctx, id)
	if err != nil {
		return store.Run{}, err
	}
	if err := s.reviewer(ctx, old); err != nil {
		return store.Run{}, err
	}
	now := s.now()
	return s.Store.UpdateRun(ctx, id, func(r *store.Run) error {
		if r.State != store.Waiting {
			return store.ErrTransition
		}
		r.State = to
		if to != store.Failed {
			return nil
		}
		r.Finished = now
		for i := range r.Jobs {
			r.Jobs[i].State, r.Jobs[i].Finished = store.Failed, now
		}
		return nil
	})
}

// reviewer checks the caller against the reviewers of the run's
// environments that want approval.
func (s *Server) reviewer(ctx context.Context, run store.Run) error {
	p := principalOf(ctx)
	for _, j := range run.Jobs {
		if j.Environment == "" || j.Refused != "" || s.Environments == nil {
			continue
		}
		rules, err := s.Environments.Get(ctx, j.Environment)
		if err != nil {
			return err
		}
		if rules.NeedsReview() && !rules.Reviewer(p.Name, p.Has(ScopeAdmin)) {
			return ErrNotReviewer
		}
	}
	return nil
}

// itemOf is a stored run's queue item.
func itemOf(r store.Run) sched.Item {
	return sched.Item{ID: r.ID, Priority: r.Priority, Group: r.Group, CancelInProgress: r.CancelInProgress, Labels: r.Labels,
		Untrusted: r.Untrusted, Needs: r.Needs}
}
