package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/trigger"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/inputs"
)

// HookReply lists the runs a webhook delivery fired (a redelivery: the
// same runs, nothing new).
type HookReply struct {
	Runs []string `json:"runs"`
}

// hook takes a forge webhook (RFC 009 slice 5). It carries no token: the
// delivery's signature, made with a configured hook's secret, is its
// authentication.
func (s *Server) hook(w http.ResponseWriter, r *http.Request) error {
	if s.Hooks == nil || s.Workflows == nil {
		return ErrNoStore
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return &badRequest{msg: "body: " + err.Error()}
	}
	wh := trigger.Webhooks{Hooks: s.Hooks, Registry: s.Workflows, Submit: s}
	ids, err := wh.Deliver(r.Context(), r.PathValue("forge"), r.Header, body)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, HookReply{Runs: ids})
	return nil
}

// Fire queues a run of a registered workflow version for a trigger (cron,
// webhook): every job, inputs at their defaults. It is the triggers'
// trigger.Submitter; a run with f.ID already stored is store.ErrExists.
func (s *Server) Fire(ctx context.Context, f trigger.Fire) error {
	if s.Workflows == nil {
		return ErrNoStore
	}
	reg, err := s.Workflows.GetWorkflow(ctx, f.Workflow, f.Version)
	if err != nil {
		return err
	}
	wf, ds := spec.Parse(f.Workflow, reg.Source)
	if ds.HasErrors() {
		return &badRequest{msg: "workflow has errors", details: lines(ds.Errors())}
	}
	p, err := plan.New(wf)
	if err != nil {
		return err
	}
	in, err := inputs.Resolve(wf, nil)
	if err != nil {
		return err
	}
	var payload []byte
	if f.Payload != nil {
		if payload, err = json.Marshal(f.Payload); err != nil {
			return err
		}
	}
	run, item, err := s.planned(ctx, store.Run{ID: f.ID, Workflow: f.Workflow, Source: reg.Source, Inputs: in, Event: f.Event,
		Untrusted: f.Untrusted, Payload: payload}, p)
	if err != nil {
		return err
	}
	return s.queueRun(ctx, run, item)
}
