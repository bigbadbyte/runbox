package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

// The worker endpoints' JSON shapes (RFC 005 slice 5): a remote worker
// leases a run, then starts, records and finishes it with its lease; a
// stale lease is refused (409, code "stale").
type (
	// LeaseRequest asks for a run this worker can run.
	LeaseRequest struct {
		Worker string   `json:"worker"`
		Labels []string `json:"labels,omitempty"`
		// Capacity is what the worker can admit (none: any run).
		Capacity *sched.Resources `json:"capacity,omitempty"`
	}
	// LeaseJSON is a worker's hold on a run.
	LeaseJSON struct {
		ID      string    `json:"id"`
		Attempt int       `json:"attempt"`
		Worker  string    `json:"worker"`
		Expires time.Time `json:"expires"`
	}
	// LeaseReply holds the lease, if there was a run to lease.
	LeaseReply struct {
		Lease *LeaseJSON `json:"lease,omitempty"`
	}
	// WorkJSON is a started run with what a worker needs to run it.
	WorkJSON struct {
		Run    RunJSON `json:"run"`
		Source string  `json:"source"`
		// Payload is the trigger's github context (event, ref, sha, …).
		Payload json.RawMessage `json:"payload,omitempty"`
	}
	// RecordJSON is an event of a job instance.
	RecordJSON struct {
		Job  string          `json:"job,omitempty"`
		At   time.Time       `json:"at"`
		Type string          `json:"type"`
		Data json.RawMessage `json:"data,omitempty"`
	}
	// RecordRequest records events of the leased run.
	RecordRequest struct {
		Lease  LeaseJSON    `json:"lease"`
		Events []RecordJSON `json:"events"`
	}
	// FinishRequest ends the leased run.
	FinishRequest struct {
		Lease LeaseJSON         `json:"lease"`
		State string            `json:"state"`
		Jobs  map[string]string `json:"jobs,omitempty"`
		Error string            `json:"error,omitempty"`
	}
	// StateJSON is a run's state.
	StateJSON struct {
		State string `json:"state"`
	}
	// ValuesJSON is the leased run's vars and the secrets its jobs may see
	// (only its lease holder gets them).
	ValuesJSON struct {
		Vars    map[string]string `json:"vars"`
		Secrets map[string]string `json:"secrets"`
		// Environments: the values of the jobs in each deployment
		// environment (its scope over the run's).
		Environments map[string]EnvValuesJSON `json:"environments,omitempty"`
	}
	// EnvValuesJSON is an environment's jobs' vars and secrets.
	EnvValuesJSON struct {
		Vars    map[string]string `json:"vars"`
		Secrets map[string]string `json:"secrets"`
	}
	// Ack is an empty success reply.
	Ack struct{}
)

// Lease and LeaseJSON convert.
func (l LeaseJSON) Lease() sched.Lease {
	return sched.Lease{ID: l.ID, Attempt: l.Attempt, Worker: l.Worker, Expires: l.Expires}
}

// LeaseOf is l as JSON.
func LeaseOf(l sched.Lease) LeaseJSON {
	return LeaseJSON{ID: l.ID, Attempt: l.Attempt, Worker: l.Worker, Expires: l.Expires}
}

func (s *Server) ledger() ledger.Local {
	return ledger.Local{Store: s.Store, Queue: s.Queue, Now: s.Now, Vars: s.Vars, Secrets: s.Secrets}
}

func (s *Server) lease(w http.ResponseWriter, r *http.Request) error {
	var req LeaseRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if req.Worker == "" {
		return &badRequest{msg: "worker: required"}
	}
	var out LeaseReply
	l, ok, err := s.leaseAs(r, req)
	if err != nil {
		return err
	}
	if ok {
		j := LeaseOf(l)
		out.Lease = &j
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// withLease decodes a lease body and runs fn with it.
func withLease(w http.ResponseWriter, r *http.Request, fn func(sched.Lease) (any, error)) error {
	var req LeaseJSON
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := mayUse(r, req.Lease()); err != nil {
		return err
	}
	out, err := fn(req.Lease())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) error {
	return withLease(w, r, func(l sched.Lease) (any, error) {
		next, err := s.ledger().Heartbeat(r.Context(), l)
		return LeaseOf(next), err
	})
}

func (s *Server) complete(w http.ResponseWriter, r *http.Request) error {
	return withLease(w, r, func(l sched.Lease) (any, error) { return Ack{}, s.ledger().Complete(r.Context(), l) })
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) error {
	return withLease(w, r, func(l sched.Lease) (any, error) {
		run, err := s.ledger().Start(r.Context(), l)
		return WorkJSON{Run: runJSON(run), Source: string(run.Source), Payload: run.Payload}, err
	})
}

func (s *Server) values(w http.ResponseWriter, r *http.Request) error {
	return withLease(w, r, func(l sched.Lease) (any, error) {
		v, err := s.ledger().Values(r.Context(), l)
		return valuesJSON(v), err
	})
}

func (s *Server) runState(w http.ResponseWriter, r *http.Request) error {
	return withLease(w, r, func(l sched.Lease) (any, error) {
		st, err := s.ledger().State(r.Context(), l)
		return StateJSON{State: string(st)}, err
	})
}

func (s *Server) record(w http.ResponseWriter, r *http.Request) error {
	var req RecordRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := mayUse(r, req.Lease.Lease()); err != nil {
		return err
	}
	recs := make([]ledger.Record, len(req.Events))
	for i, e := range req.Events {
		recs[i] = ledger.Record{Job: e.Job, At: e.At, Type: e.Type, Data: e.Data}
	}
	if err := s.ledger().Record(r.Context(), req.Lease.Lease(), recs...); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, Ack{})
	return nil
}

func (s *Server) finish(w http.ResponseWriter, r *http.Request) error {
	var req FinishRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := mayUse(r, req.Lease.Lease()); err != nil {
		return err
	}
	end := ledger.End{State: store.State(req.State), Error: req.Error, Jobs: map[string]store.State{}}
	for j, st := range req.Jobs {
		end.Jobs[j] = store.State(st)
	}
	if err := s.ledger().Finish(r.Context(), req.Lease.Lease(), end); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, Ack{})
	return nil
}

func valuesJSON(v ledger.Values) ValuesJSON {
	out := ValuesJSON{Vars: v.Vars, Secrets: v.Secrets}
	for name, ev := range v.Environments {
		if out.Environments == nil {
			out.Environments = map[string]EnvValuesJSON{}
		}
		out.Environments[name] = EnvValuesJSON(ev)
	}
	return out
}
