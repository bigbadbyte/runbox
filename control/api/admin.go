package api

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// The management endpoints (RFC 009 slice 8, QUESTIONS.md Q37), scope
// admin: pools and their runners, workers and what they hold, tokens.
type (
	// PoolJSON is a pool and its registered runners.
	PoolJSON struct {
		Name    string       `json:"name"`
		Runners []PoolRunner `json:"runners"`
	}
	// PoolList is every pool with runners.
	PoolList struct {
		Pools []PoolJSON `json:"pools"`
	}
	// WorkerLease is a run a worker holds now.
	WorkerLease struct {
		Worker   string    `json:"worker"`
		Run      string    `json:"run"`
		Workflow string    `json:"workflow,omitempty"`
		Attempt  int       `json:"attempt"`
		Expires  time.Time `json:"expires"`
	}
	// WorkerList is every live lease, by worker.
	WorkerList struct {
		Leases []WorkerLease `json:"leases"`
	}
	// TokenInfo is a token's name and scopes (never the token).
	TokenInfo struct {
		Name   string  `json:"name"`
		Scopes []Scope `json:"scopes"`
	}
	// TokenList is every API token.
	TokenList struct {
		Tokens []TokenInfo `json:"tokens"`
	}
	// TokenRequest issues a token.
	TokenRequest struct {
		Name   string  `json:"name"`
		Scopes []Scope `json:"scopes"`
	}
	// TokenReply is a new token: shown once, kept only as a hash.
	TokenReply struct {
		Name  string `json:"name"`
		Token string `json:"token"`
	}
)

// TokenStore is the API tokens, editable (the -tokens file by default).
type TokenStore interface {
	Auth
	List(ctx context.Context) ([]TokenInfo, error)
	// Issue makes a token named name (unique) with scopes.
	Issue(ctx context.Context, name string, scopes []Scope) (string, error)
	// Revoke drops the token named name; an unknown name is no error.
	Revoke(ctx context.Context, name string) error
}

var (
	// ErrTokenExists: a token of that name exists already.
	ErrTokenExists = errors.New("api: a token of that name exists")
	// ErrBadToken: a token name isn't one word, or a scope is unknown.
	ErrBadToken = errors.New("api: bad token request")
)

func (s *Server) pools(w http.ResponseWriter, r *http.Request) error {
	rs, err := s.runners()
	if err != nil {
		return err
	}
	out := PoolList{Pools: []PoolJSON{}}
	for _, name := range rs.Pools() {
		p := PoolJSON{Name: name, Runners: []PoolRunner{}}
		for _, ri := range rs.List(name) {
			p.Runners = append(p.Runners, PoolRunner{ID: ri.ID, Name: ri.Name, Run: ri.Run})
		}
		out.Pools = append(out.Pools, p)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) revokeRunner(w http.ResponseWriter, r *http.Request) error {
	rs, err := s.runners()
	if err != nil {
		return err
	}
	if err := rs.Revoke(r.PathValue("pool"), r.PathValue("id")); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, Ack{})
	return nil
}

func (s *Server) workers(w http.ResponseWriter, r *http.Request) error {
	out := WorkerList{Leases: []WorkerLease{}}
	for _, l := range s.Queue.Leases() {
		wl := WorkerLease{Worker: l.Worker, Run: l.ID, Attempt: l.Attempt, Expires: l.Expires}
		if run, err := s.Store.GetRun(r.Context(), l.ID); err == nil {
			wl.Workflow = run.Workflow
		}
		out.Leases = append(out.Leases, wl)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) tokenStore() (TokenStore, error) {
	if s.Tokens == nil {
		return nil, ErrNoStore
	}
	return s.Tokens, nil
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) error {
	ts, err := s.tokenStore()
	if err != nil {
		return err
	}
	list, err := ts.List(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, TokenList{Tokens: append([]TokenInfo{}, list...)})
	return nil
}

func (s *Server) issueToken(w http.ResponseWriter, r *http.Request) error {
	ts, err := s.tokenStore()
	if err != nil {
		return err
	}
	var req TokenRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	tok, err := ts.Issue(r.Context(), req.Name, req.Scopes)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, TokenReply{Name: req.Name, Token: tok})
	return nil
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) error {
	ts, err := s.tokenStore()
	if err != nil {
		return err
	}
	if err := ts.Revoke(r.Context(), r.PathValue("name")); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, Ack{})
	return nil
}
