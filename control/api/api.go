// Package api is the control plane's HTTP+JSON API, /api/v1 (RFC 005
// design 2). Endpoints are a table (add one: add a route); the same table
// produces the OpenAPI document. Every route needs a token with its scope.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/bigbadbyte/runbox/control/env"
	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/trigger"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

// Server serves the API.
type Server struct {
	Store store.Store
	Queue *sched.Queue
	Auth  Auth
	// Runners keeps pools' runner registrations (nil: no pool endpoints
	// work); put it in Auth too (Chain) so runner tokens authenticate.
	Runners Runners
	// Tokens are the API tokens the admin endpoints edit (nil: those
	// answer 404 no-store); put it in Auth too (Chain).
	Tokens TokenStore
	// Vars and Secrets keep the runs' variables and secrets (nil: none
	// stored, and their endpoints answer 404 no-store).
	Vars, Secrets kv.Store
	// Workflows is the workflow registry (nil: none; its endpoints answer
	// 404 no-store and runs must carry their source).
	Workflows store.Workflows
	// Artifacts keep the runs' artifacts (nil: none; their endpoints
	// answer 404 no-store). MaxArtifact caps an upload (0: 1 GiB).
	Artifacts   rstore.Artifacts
	MaxArtifact int64
	// Hooks are the forge webhooks whose signed deliveries fire registered
	// workflows (nil, or no Workflows: /api/v1/hooks answers 404 no-store).
	Hooks trigger.Hooks
	// Environments are the deployment environments' protection rules
	// (nil: none protected; RFC 007).
	Environments env.Environments
	Now          func() time.Time // nil: time.Now
	NewID        func() string    // run IDs; nil: 16 random hex bytes
	// StreamPoll is how often an event stream checks for news (0: 500ms).
	StreamPoll time.Duration
}

// route is one endpoint.
type route struct {
	Method, Path string // a net/http pattern path, e.g. /api/v1/runs/{id}
	Scope        Scope
	Summary      string
	Query        []string // optional query parameters (OpenAPI)
	Request      any      // a sample of the JSON body (OpenAPI), or nil
	Response     any      // a sample of the JSON reply (OpenAPI)
	Status       int      // the success status
	Stream       bool     // the reply is text/event-stream of Response
	// Upload and Download: the request body or the reply is raw bytes
	// (application/octet-stream), not JSON.
	Upload, Download bool
	// Public routes take no token: the handler authenticates the request
	// itself (a webhook's signature).
	Public bool
	handle func(s *Server, w http.ResponseWriter, r *http.Request) error
}

// Handler returns the API's http.Handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.Method+" "+rt.Path, s.wrap(rt))
	}
	mux.HandleFunc("GET /api/v1/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, OpenAPI())
	})
	return mux
}

func (s *Server) wrap(rt route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rt.Public {
			if err := rt.handle(s, w, r); err != nil {
				writeErr(w, err)
			}
			return
		}
		p, err := s.Auth.Authenticate(r)
		if err == nil && !p.Has(rt.Scope) {
			err = ErrForbidden
		}
		if err == nil {
			err = rt.handle(s, w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
		}
		if err != nil {
			writeErr(w, err)
		}
	}
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) newID() string {
	if s.NewID != nil {
		return s.NewID()
	}
	return randHex(16)
}

// Error is the body of every error reply.
type Error struct {
	Error   string   `json:"error"`
	Code    string   `json:"code,omitempty"` // a stable kind, e.g. "stale" (see Codes)
	Details []string `json:"details,omitempty"`
}

// badRequest is a client error with details (e.g. workflow diagnostics).
type badRequest struct {
	msg     string
	details []string
}

func (e *badRequest) Error() string { return e.msg }

// Codes are the error kinds a reply names in its "code", so a client can
// tell them apart (add a kind: add an entry); statuses map them to HTTP.
var Codes = []struct {
	Err    error
	Code   string
	Status int
}{
	{ErrUnauthenticated, "unauthenticated", http.StatusUnauthorized},
	{trigger.ErrSignature, "bad-signature", http.StatusUnauthorized},
	{trigger.ErrUnknownForge, "unknown-forge", http.StatusNotFound},
	{ErrForbidden, "forbidden", http.StatusForbidden},
	{ErrNotReviewer, "not-reviewer", http.StatusForbidden},
	{store.ErrNotFound, "not-found", http.StatusNotFound},
	{sched.ErrNotFound, "not-queued", http.StatusNotFound},
	{store.ErrTransition, "transition", http.StatusConflict},
	{sched.ErrFinished, "finished", http.StatusConflict},
	{sched.ErrStale, "stale", http.StatusConflict},
	{store.ErrExists, "exists", http.StatusConflict},
	{ErrRunnerExists, "runner-exists", http.StatusConflict},
	{ErrNoPools, "no-pools", http.StatusNotFound},
	{ErrNoStore, "no-store", http.StatusNotFound},
	{kv.ErrName, "bad-name", http.StatusBadRequest},
	{ErrTokenExists, "token-exists", http.StatusConflict},
	{ErrBadToken, "bad-token", http.StatusBadRequest},
	{kv.ErrScope, "bad-scope", http.StatusBadRequest},
	{kv.ErrNoScopes, "no-scopes", http.StatusNotFound},
	{rstore.ErrNotFound, "no-artifact", http.StatusNotFound},
	{rstore.ErrExists, "artifact-exists", http.StatusConflict},
	{rstore.ErrName, "bad-artifact-name", http.StatusBadRequest},
}

func writeErr(w http.ResponseWriter, err error) {
	var br *badRequest
	if errors.As(err, &br) {
		writeJSON(w, http.StatusBadRequest, Error{Error: br.msg, Details: br.details})
		return
	}
	for _, m := range Codes {
		if errors.Is(err, m.Err) {
			writeJSON(w, m.Status, Error{Error: err.Error(), Code: m.Code})
			return
		}
	}
	writeJSON(w, http.StatusInternalServerError, Error{Error: "internal error"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // a write error means the client left
}
