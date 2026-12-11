package api

import (
	"errors"
	"net/http"
	"strconv"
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
		// Capacity is what its sandbox can admit (none: any run).
		Capacity *sched.Resources `json:"capacity,omitempty"`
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
	reg, err := rs.Register(principalOf(r.Context()).Name, sched.Offer{Worker: req.Name, Labels: req.Labels, Capacity: capacityOf(req.Capacity)})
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
	capacity, err := capacityQuery(r)
	if err != nil {
		return err
	}
	out := PoolStatus{Demand: s.Queue.PendingWithin(labels, capacity), Runners: []PoolRunner{}}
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
// its registered labels and capacity.
func (s *Server) leaseAs(r *http.Request, req LeaseRequest) (sched.Lease, bool, error) {
	p := principalOf(r.Context())
	if !p.Runner {
		return s.ledger().Lease(r.Context(), sched.Offer{Worker: req.Worker, Labels: req.Labels, Capacity: capacityOf(req.Capacity)})
	}
	if req.Worker != p.Name {
		return sched.Lease{}, false, ErrForbidden
	}
	var l sched.Lease
	ok, err := s.Runners.Bind(p.Name, func() (string, bool) {
		var ok bool
		l, ok, _ = s.ledger().Lease(r.Context(), sched.Offer{Worker: p.Name, Labels: p.Labels, Capacity: p.Capacity})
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

func capacityOf(c *sched.Resources) sched.Resources {
	if c == nil {
		return sched.Resources{}
	}
	return *c
}

// capacityQuery reads ?cpus=&memoryMB=&diskMB= (absent: no limit).
func capacityQuery(r *http.Request) (sched.Resources, error) {
	var c sched.Resources
	q := r.URL.Query()
	for _, f := range []struct {
		name string
		set  func(float64)
	}{
		{"cpus", func(v float64) { c.CPUs = v }},
		{"memoryMB", func(v float64) { c.MemoryMB = int64(v) }},
		{"diskMB", func(v float64) { c.DiskMB = int64(v) }},
	} {
		if s := q.Get(f.name); s != "" {
			v, err := strconv.ParseFloat(s, 64)
			if err != nil || v < 0 {
				return c, &badRequest{msg: f.name + ": want a number >= 0"}
			}
			f.set(v)
		}
	}
	return c, nil
}
