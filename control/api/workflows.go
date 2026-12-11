package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/spec"
)

// The workflow registry endpoints (RFC 009 slice 4): a workflow is pushed
// by name; each distinct source is a version (its SHA-256), never changed
// once stored. A run names a registered workflow instead of carrying its
// source.
type (
	// WorkflowRequest pushes a workflow version.
	WorkflowRequest struct {
		Source string `json:"source"`
	}
	// WorkflowJSON is a workflow version; Source only when one is read.
	WorkflowJSON struct {
		Name    string    `json:"name"`
		Version string    `json:"version"`
		Created time.Time `json:"created"`
		Source  string    `json:"source,omitempty"`
		// New: this push stored a new version (false: it was there).
		New bool `json:"new,omitempty"`
	}
	// WorkflowList lists versions, newest first.
	WorkflowList struct {
		Workflows []WorkflowJSON `json:"workflows"`
	}
)

// wfName: a letter or digit, then letters, digits, '.', '_' or '-'.
var wfName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

func (s *Server) registry(name string) (store.Workflows, error) {
	if s.Workflows == nil {
		return nil, ErrNoStore
	}
	if !wfName.MatchString(name) {
		return nil, &badRequest{msg: "workflow name: a letter or digit, then letters, digits, '.', '_' or '-' (at most 100)"}
	}
	return s.Workflows, nil
}

func wfJSON(w store.Workflow) WorkflowJSON {
	return WorkflowJSON{Name: w.Name, Version: w.Version, Created: w.Created, Source: string(w.Source)}
}

func (s *Server) putWorkflow(w http.ResponseWriter, r *http.Request) error {
	reg, err := s.registry(r.PathValue("name"))
	if err != nil {
		return err
	}
	var req WorkflowRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if req.Source == "" {
		return &badRequest{msg: "source is required"}
	}
	if _, ds := spec.Parse(r.PathValue("name"), []byte(req.Source)); ds.HasErrors() {
		return &badRequest{msg: "workflow has errors", details: lines(ds.Errors())}
	}
	sum := sha256.Sum256([]byte(req.Source))
	wf := store.Workflow{Name: r.PathValue("name"), Version: hex.EncodeToString(sum[:]), Source: []byte(req.Source), Created: s.now()}
	created, err := reg.PutWorkflow(r.Context(), wf)
	if err != nil {
		return err
	}
	if !created {
		if wf, err = reg.GetWorkflow(r.Context(), wf.Name, wf.Version); err != nil {
			return err
		}
	}
	out := wfJSON(wf)
	out.Source, out.New = "", created
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) getWorkflow(w http.ResponseWriter, r *http.Request) error {
	reg, err := s.registry(r.PathValue("name"))
	if err != nil {
		return err
	}
	wf, err := reg.GetWorkflow(r.Context(), r.PathValue("name"), r.URL.Query().Get("version"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, wfJSON(wf))
	return nil
}

func (s *Server) listWorkflows(w http.ResponseWriter, r *http.Request) error {
	if s.Workflows == nil {
		return ErrNoStore
	}
	ws, err := s.Workflows.ListWorkflows(r.Context(), r.URL.Query().Get("name"))
	if err != nil {
		return err
	}
	out := WorkflowList{Workflows: []WorkflowJSON{}}
	for _, wf := range ws {
		out.Workflows = append(out.Workflows, wfJSON(wf))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// registered fills a by-name submit's source from the registry (the given
// version, else the newest); a submit with a source is left alone.
func (s *Server) registered(ctx context.Context, req *SubmitRequest) error {
	if req.Source != "" {
		if req.Version != "" {
			return &badRequest{msg: "give source or version, not both"}
		}
		return nil
	}
	reg, err := s.registry(req.Workflow)
	if err != nil {
		return err
	}
	wf, err := reg.GetWorkflow(ctx, req.Workflow, req.Version)
	if err != nil {
		return err
	}
	req.Source = string(wf.Source)
	return nil
}
