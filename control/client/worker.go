package client

import (
	"context"
	"net/url"
	"strings"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

// The worker calls (RFC 005 slice 5): Client is a worker.Queue and a
// worker.Ledger over /api/v1/worker/*, for a remote worker whose token has
// the workers:run scope.

// Lease leases a run for worker, if one is queued for its labels.
func (c *Client) Lease(ctx context.Context, worker string, labels []string) (sched.Lease, bool, error) {
	var out api.LeaseReply
	if err := c.json(ctx, "POST /api/v1/worker/lease", api.LeaseRequest{Worker: worker, Labels: labels}, &out); err != nil {
		return sched.Lease{}, false, err
	}
	if out.Lease == nil {
		return sched.Lease{}, false, nil
	}
	return out.Lease.Lease(), true, nil
}

// Heartbeat renews a lease.
func (c *Client) Heartbeat(ctx context.Context, l sched.Lease) (sched.Lease, error) {
	var out api.LeaseJSON
	if err := c.json(ctx, "POST /api/v1/worker/heartbeat", api.LeaseOf(l), &out); err != nil {
		return sched.Lease{}, err
	}
	return out.Lease(), nil
}

// Complete ends a lease's queue item.
func (c *Client) Complete(ctx context.Context, l sched.Lease) error {
	return c.json(ctx, "POST /api/v1/worker/complete", api.LeaseOf(l), &api.Ack{})
}

// Start starts the leased run and returns it with its workflow.
func (c *Client) Start(ctx context.Context, l sched.Lease) (store.Run, error) {
	var out api.WorkJSON
	if err := c.json(ctx, "POST /api/v1/worker/start", api.LeaseOf(l), &out); err != nil {
		return store.Run{}, err
	}
	return runOf(out), nil
}

func runOf(w api.WorkJSON) store.Run {
	r := w.Run
	run := store.Run{ID: r.ID, Workflow: r.Workflow, Version: r.Version, Source: []byte(w.Source), Inputs: r.Inputs,
		State: store.State(r.State), Created: r.Created, Labels: r.Labels, Event: r.Event, Untrusted: r.Untrusted,
		Payload: []byte(w.Payload)}
	if r.Finished != nil {
		run.Finished = *r.Finished
	}
	for _, j := range r.Jobs {
		run.Jobs = append(run.Jobs, store.Job{Name: j.Name, State: store.State(j.State), Worker: j.Worker, Steps: j.Steps, Done: j.Done})
	}
	return run
}

// Values reads the leased run's vars and the secrets its jobs may see.
func (c *Client) Values(ctx context.Context, l sched.Lease) (ledger.Values, error) {
	var out api.ValuesJSON
	err := c.json(ctx, "POST /api/v1/worker/values", api.LeaseOf(l), &out)
	return ledger.Values{Vars: out.Vars, Secrets: out.Secrets}, err
}

// State reads the leased run's state.
func (c *Client) State(ctx context.Context, l sched.Lease) (store.State, error) {
	var out api.StateJSON
	err := c.json(ctx, "POST /api/v1/worker/state", api.LeaseOf(l), &out)
	return store.State(out.State), err
}

// Record records events of the leased run.
func (c *Client) Record(ctx context.Context, l sched.Lease, recs ...ledger.Record) error {
	req := api.RecordRequest{Lease: api.LeaseOf(l), Events: make([]api.RecordJSON, len(recs))}
	for i, r := range recs {
		req.Events[i] = api.RecordJSON{Job: r.Job, At: r.At, Type: r.Type, Data: r.Data}
	}
	return c.json(ctx, "POST /api/v1/worker/events", req, &api.Ack{})
}

// Finish ends the leased run.
func (c *Client) Finish(ctx context.Context, l sched.Lease, e ledger.End) error {
	req := api.FinishRequest{Lease: api.LeaseOf(l), State: string(e.State), Error: e.Error, Jobs: map[string]string{}}
	for j, st := range e.Jobs {
		req.Jobs[j] = string(st)
	}
	return c.json(ctx, "POST /api/v1/worker/finish", req, &api.Ack{})
}

// The pool calls (RFC 005 slice 5b): a pool token (scope pools:run)
// registers single-use runners and reads its demand.

// Register registers a runner of this pool; labels nil: any.
func (c *Client) Register(ctx context.Context, name string, labels []string) (api.Registration, error) {
	var out api.Registration
	err := c.json(ctx, "POST /api/v1/pool/runners", api.RegisterRequest{Name: name, Labels: labels}, &out)
	return out, err
}

// Revoke revokes a runner of this pool.
func (c *Client) Revoke(ctx context.Context, id string) error {
	return c.json(ctx, "DELETE /api/v1/pool/runners/"+url.PathEscape(id), nil, &api.Ack{})
}

// PoolStatus is this pool's demand for labels and its runners.
func (c *Client) PoolStatus(ctx context.Context, labels []string) (api.PoolStatus, error) {
	var out api.PoolStatus
	q := ""
	if len(labels) > 0 {
		q = "?labels=" + url.QueryEscape(strings.Join(labels, ","))
	}
	err := c.json(ctx, "GET /api/v1/pool/status"+q, nil, &out)
	return out, err
}
