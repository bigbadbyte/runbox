package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/bigbadbyte/runbox/control/sched"
)

// The pool endpoints' JSON shapes (RFC 005 slice 5b, QUESTIONS.md Q28): a
// pool registers a single-use runner per sandbox it starts and reads its
// demand and its runners' runs.
type (
	// RegisterRequest registers a runner of the calling pool.
	RegisterRequest struct {
		Name   string   `json:"name"`
		Labels []string `json:"labels,omitempty"` // the runs-on labels it serves (none: any)
	}
	// PoolRunner is a registered runner and the state of its run.
	PoolRunner struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Run      string `json:"run,omitempty"`      // the run it leased ("" none yet)
		Workflow string `json:"workflow,omitempty"` // that run's workflow
		State    string `json:"state,omitempty"`    // and state
	}
	// PoolStatus is a pool's demand and runners.
	PoolStatus struct {
		Demand  int          `json:"demand"` // queued runs its labels can serve now + its runners' unfinished runs
		Runners []PoolRunner `json:"runners"`
	}
)

// ErrNoPools: the server keeps no runner registrations (Server.Runners).
var ErrNoPools = errors.New("api: this server has no runner pools")

func (s *Server) runners() (Runners, error) {
	if s.Runners == nil {
		return nil, ErrNoPools
	}
	return s.Runners, nil
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) error {
	rs, err := s.runners()
	if err != nil {
		return err
	}
	var req RegisterRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if req.Name == "" || strings.ContainsAny(req.Name, " \t\n") {
		return &badRequest{msg: "name: required, without spaces"}
	}
	if len(req.Labels) == 0 {
		req.Labels = []string{sched.AnyLabel}
	}
	reg, err := rs.Register(principalOf(r.Context()).Name, req.Name, req.Labels)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, reg)
	return nil
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) error {
	rs, err := s.runners()
	if err != nil {
		return err
	}
	if err := rs.Revoke(principalOf(r.Context()).Name, r.PathValue("id")); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, Ack{})
	return nil
}

func (s *Server) poolStatus(w http.ResponseWriter, r *http.Request) error {
	rs, err := s.runners()
	if err != nil {
		return err
	}
	labels := []string{sched.AnyLabel}
	if l := r.URL.Query().Get("labels"); l != "" {
		labels = strings.Split(l, ",")
	}
	out := PoolStatus{Demand: s.Queue.Pending(labels), Runners: []PoolRunner{}}
	for _, ri := range rs.List(principalOf(r.Context()).Name) {
		pr := PoolRunner{ID: ri.ID, Name: ri.Name, Run: ri.Run}
		if ri.Run != "" {
			run, err := s.Store.GetRun(r.Context(), ri.Run)
			if err != nil {
				return err
			}
			pr.Workflow, pr.State = run.Workflow, string(run.State)
			if !run.State.Final() {
				out.Demand++
			}
		}
		out.Runners = append(out.Runners, pr)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// leaseAs leases for a worker: a pool's runner leases once, as itself, with
// its registered labels.
func (s *Server) leaseAs(r *http.Request, req LeaseRequest) (sched.Lease, bool, error) {
	p := principalOf(r.Context())
	if !p.Runner {
		return s.ledger().Lease(r.Context(), req.Worker, req.Labels)
	}
	if req.Worker != p.Name {
		return sched.Lease{}, false, ErrForbidden
	}
	var l sched.Lease
	ok, err := s.Runners.Bind(p.Name, func() (string, bool) {
		var ok bool
		l, ok, _ = s.ledger().Lease(r.Context(), p.Name, p.Labels)
		return l.ID, ok
	})
	return l, ok, err
}

// mayUse refuses a runner's call about a lease that isn't its own.
func mayUse(r *http.Request, l sched.Lease) error {
	if p := principalOf(r.Context()); p.Runner && l.Worker != p.Name {
		return ErrForbidden
	}
	return nil
}
