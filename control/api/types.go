package api

import (
	"encoding/json"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

// The JSON shapes of /api/v1 (a versioned interface: change only by adding
// optional fields).
type (
	// SubmitRequest submits a workflow run.
	SubmitRequest struct {
		Workflow string            `json:"workflow"`          // a name for the run list, or a registered workflow
		Source   string            `json:"source,omitempty"`  // the workflow file's text ("": the registered one)
		Version  string            `json:"version,omitempty"` // a registered version ("": the newest)
		Inputs   map[string]string `json:"inputs,omitempty"`  // typed by the declarations
		Jobs     []string          `json:"jobs,omitempty"`    // only these jobs and what they need
		Priority int               `json:"priority,omitempty"`
	}
	// JobJSON is a job of a run.
	JobJSON struct {
		Name   string `json:"name"`
		State  string `json:"state"`
		Worker string `json:"worker,omitempty"`
		Steps  int    `json:"steps"`
		Done   int    `json:"done"`
		// Environment is the job's deployment environment; Refused says
		// why its rules refused this run (the job fails without running).
		Environment string `json:"environment,omitempty"`
		Refused     string `json:"refused,omitempty"`
	}
	// RunJSON is a run.
	RunJSON struct {
		ID       string         `json:"id"`
		Workflow string         `json:"workflow"`
		Version  string         `json:"version"`
		Inputs   map[string]any `json:"inputs,omitempty"`
		State    string         `json:"state"`
		Created  time.Time      `json:"created"`
		Finished *time.Time     `json:"finished,omitempty"`
		Jobs     []JobJSON      `json:"jobs"`
		Labels   []string       `json:"labels,omitempty"`  // runs-on labels a worker needs
		RerunOf  string         `json:"rerunOf,omitempty"` // the run this one re-runs
		// Event started the run (github.event_name; "": workflow_dispatch).
		Event string `json:"event,omitempty"`
		// Untrusted: a fork pull request's run (no secrets, isolating workers only).
		Untrusted bool `json:"untrusted,omitempty"`
		// Needs: the most any of its jobs asks of a host (only workers whose
		// capacity fits lease it).
		Needs *sched.Resources `json:"needs,omitempty"`
	}
	// RerunRequest re-runs a finished run; Failed: only its jobs that didn't
	// succeed (and the jobs they need).
	RerunRequest struct {
		Failed bool `json:"failed,omitempty"`
	}
	// RunList is a page of runs, newest first.
	RunList struct {
		Runs []RunJSON `json:"runs"`
	}
	// EventJSON is one entry of a run's event log.
	EventJSON struct {
		Seq  int64           `json:"seq"`
		At   time.Time       `json:"at"`
		Job  string          `json:"job,omitempty"`
		Type string          `json:"type"`
		Data json.RawMessage `json:"data,omitempty"`
	}
	// EventList is a page of events; Next is the "after" of the next read.
	EventList struct {
		Events []EventJSON `json:"events"`
		Next   int64       `json:"next"`
	}
)

func runJSON(r store.Run) RunJSON {
	out := RunJSON{ID: r.ID, Workflow: r.Workflow, Version: r.Version, Inputs: r.Inputs, State: string(r.State),
		Created: r.Created, Jobs: []JobJSON{}, Labels: r.Labels, RerunOf: r.RerunOf,
		Event: r.Event, Untrusted: r.Untrusted}
	if !r.Needs.IsZero() {
		n := r.Needs
		out.Needs = &n
	}
	if !r.Finished.IsZero() {
		f := r.Finished
		out.Finished = &f
	}
	for _, j := range r.Jobs {
		out.Jobs = append(out.Jobs, JobJSON{Name: j.Name, State: string(j.State), Worker: j.Worker, Steps: j.Steps, Done: j.Done,
			Environment: j.Environment, Refused: j.Refused})
	}
	return out
}

func eventList(evs []store.Event, after int64) EventList {
	out := EventList{Events: []EventJSON{}, Next: after}
	for _, e := range evs {
		out.Events = append(out.Events, EventJSON{Seq: e.Seq, At: e.At, Job: e.Job, Type: e.Type, Data: e.Data})
		out.Next = e.Seq
	}
	return out
}
