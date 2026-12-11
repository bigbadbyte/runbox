package api

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/bigbadbyte/runbox/control/sched"
)

// defaultMaxArtifact caps an upload when Server.MaxArtifact is 0.
const defaultMaxArtifact = 1 << 30

// leaseQuery names the lease of a worker's artifact call (its body is the
// artifact, so the lease rides in the query).
var leaseQuery = []string{"id", "attempt", "worker"}

// ArtifactList names a run's artifacts.
type ArtifactList struct {
	Artifacts []string `json:"artifacts"`
}

// LeaseQuery is l as the query of a worker's artifact call.
func LeaseQuery(l sched.Lease) string {
	return url.Values{"id": {l.ID}, "attempt": {strconv.Itoa(l.Attempt)}, "worker": {l.Worker}}.Encode()
}

// heldLease is the query's lease, if the caller may use it and it is the
// run's current one.
func (s *Server) heldLease(r *http.Request) (sched.Lease, error) {
	if s.Artifacts == nil {
		return sched.Lease{}, ErrNoStore
	}
	q := r.URL.Query()
	attempt, err := strconv.Atoi(q.Get("attempt"))
	if err != nil || q.Get("id") == "" {
		return sched.Lease{}, &badRequest{msg: "query: want the lease's id, attempt and worker"}
	}
	l := sched.Lease{ID: q.Get("id"), Attempt: attempt, Worker: q.Get("worker")}
	if err := mayUse(r, l); err != nil {
		return l, err
	}
	return l, s.Queue.Holds(l)
}

func (s *Server) putArtifact(w http.ResponseWriter, r *http.Request) error {
	l, err := s.heldLease(r)
	if err != nil {
		return err
	}
	limit := s.MaxArtifact
	if limit <= 0 {
		limit = defaultMaxArtifact
	}
	if err := s.Artifacts.Put(r.Context(), l.ID, r.PathValue("name"), http.MaxBytesReader(w, r.Body, limit)); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return &badRequest{msg: "artifact larger than " + strconv.FormatInt(limit, 10) + " bytes"}
		}
		return err
	}
	writeJSON(w, http.StatusCreated, Ack{})
	return nil
}

func (s *Server) leaseArtifacts(w http.ResponseWriter, r *http.Request) error {
	l, err := s.heldLease(r)
	if err != nil {
		return err
	}
	return s.listArtifacts(w, r, l.ID)
}

func (s *Server) leaseArtifact(w http.ResponseWriter, r *http.Request) error {
	l, err := s.heldLease(r)
	if err != nil {
		return err
	}
	return s.sendArtifact(w, r, l.ID)
}

// knownRun checks the run exists (an unknown run is not-found, not an
// empty list).
func (s *Server) knownRun(r *http.Request) (string, error) {
	if s.Artifacts == nil {
		return "", ErrNoStore
	}
	id := r.PathValue("id")
	_, err := s.Store.GetRun(r.Context(), id)
	return id, err
}

func (s *Server) runArtifacts(w http.ResponseWriter, r *http.Request) error {
	id, err := s.knownRun(r)
	if err != nil {
		return err
	}
	return s.listArtifacts(w, r, id)
}

func (s *Server) runArtifact(w http.ResponseWriter, r *http.Request) error {
	id, err := s.knownRun(r)
	if err != nil {
		return err
	}
	return s.sendArtifact(w, r, id)
}

func (s *Server) listArtifacts(w http.ResponseWriter, r *http.Request, run string) error {
	names, err := s.Artifacts.List(r.Context(), run)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, ArtifactList{Artifacts: append([]string{}, names...)})
	return nil
}

func (s *Server) sendArtifact(w http.ResponseWriter, r *http.Request, run string) error {
	rc, err := s.Artifacts.Get(r.Context(), run, r.PathValue("name"))
	if err != nil {
		return err
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc) // a write error means the client left
	return nil
}
