package client

import (
	"context"
	"net/url"
	"strconv"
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
func (c *Client) Lease(ctx context.Context, o sched.Offer) (sched.Lease, bool, error) {
	var out api.LeaseReply
	req := api.LeaseRequest{Worker: o.Worker, Labels: o.Labels}
	if !o.Capacity.IsZero() {
		req.Capacity = &o.Capacity
	}
	if err := c.json(ctx, "POST /api/v1/worker/lease", req, &out); err != nil {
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
		run.Jobs = append(run.Jobs, store.Job{Name: j.Name, State: store.State(j.State), Worker: j.Worker, Steps: j.Steps, Done: j.Done,
			Environment: j.Environment, Refused: j.Refused})
	}
	return run
}

// Values reads the leased run's vars and the secrets its jobs may see.
func (c *Client) Values(ctx context.Context, l sched.Lease) (ledger.Values, error) {
	var out api.ValuesJSON
	err := c.json(ctx, "POST /api/v1/worker/values", api.LeaseOf(l), &out)
	v := ledger.Values{Vars: out.Vars, Secrets: out.Secrets}
	for name, ev := range out.Environments {
		if v.Environments == nil {
			v.Environments = map[string]ledger.EnvValues{}
		}
		v.Environments[name] = ledger.EnvValues(ev)
	}
	return v, err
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

// Register registers runner o.Worker of this pool, serving o.Labels (nil:
// any) within o.Capacity (zero: any run).
func (c *Client) Register(ctx context.Context, o sched.Offer) (api.Registration, error) {
	var out api.Registration
	req := api.RegisterRequest{Name: o.Worker, Labels: o.Labels}
	if !o.Capacity.IsZero() {
		req.Capacity = &o.Capacity
	}
	err := c.json(ctx, "POST /api/v1/pool/runners", req, &out)
	return out, err
}

// Revoke revokes a runner of this pool.
func (c *Client) Revoke(ctx context.Context, id string) error {
	return c.json(ctx, "DELETE /api/v1/pool/runners/"+url.PathEscape(id), nil, &api.Ack{})
}

// PoolStatus is this pool's demand for runners like o (labels nil: any;
// capacity zero: any run) and its runners.
func (c *Client) PoolStatus(ctx context.Context, o sched.Offer) (api.PoolStatus, error) {
	var out api.PoolStatus
	q := url.Values{}
	if len(o.Labels) > 0 {
		q.Set("labels", strings.Join(o.Labels, ","))
	}
	for name, v := range map[string]float64{"cpus": o.Capacity.CPUs, "memoryMB": float64(o.Capacity.MemoryMB), "diskMB": float64(o.Capacity.DiskMB)} {
		if v > 0 {
			q.Set(name, strconv.FormatFloat(v, 'f', -1, 64))
		}
	}
	path := "GET /api/v1/pool/status"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	err := c.json(ctx, path, nil, &out)
	return out, err
}
