package api

import (
	"errors"
	"net/http"

	"github.com/bigbadbyte/runbox/control/kv"
)

// The vars and secrets endpoints (RFC 005 design 7): variables are plain
// and readable; secret values go in and never come out (only names are
// listed; a run's lease holder gets its own through /worker/values).
type (
	// ValueRequest sets a variable or a secret.
	ValueRequest struct {
		Value string `json:"value"`
	}
	// VarsJSON is every variable.
	VarsJSON struct {
		Vars map[string]string `json:"vars"`
	}
	// NamesJSON lists the secrets' names.
	NamesJSON struct {
		Names []string `json:"names"`
	}
)

// ErrNoStore: the server keeps no variables (or no secrets).
var ErrNoStore = errors.New("api: this server has no store for these values")

func storeOf(st kv.Store) (kv.Store, error) {
	if st == nil {
		return nil, ErrNoStore
	}
	return st, nil
}

func (s *Server) listVars(w http.ResponseWriter, r *http.Request) error {
	st, err := storeOf(s.Vars)
	if err != nil {
		return err
	}
	vars, err := st.Get(r.Context(), nil)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, VarsJSON{Vars: vars})
	return nil
}

func (s *Server) listSecrets(w http.ResponseWriter, r *http.Request) error {
	st, err := storeOf(s.Secrets)
	if err != nil {
		return err
	}
	names, err := st.Names(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, NamesJSON{Names: names})
	return nil
}

func (s *Server) setVar(w http.ResponseWriter, r *http.Request) error { return setValue(w, r, s.Vars) }
func (s *Server) setSecret(w http.ResponseWriter, r *http.Request) error {
	return setValue(w, r, s.Secrets)
}
func (s *Server) delVar(w http.ResponseWriter, r *http.Request) error { return delValue(w, r, s.Vars) }
func (s *Server) delSecret(w http.ResponseWriter, r *http.Request) error {
	return delValue(w, r, s.Secrets)
}

func setValue(w http.ResponseWriter, r *http.Request, st kv.Store) error {
	st, err := storeOf(st)
	if err != nil {
		return err
	}
	var req ValueRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := st.Set(r.Context(), r.PathValue("name"), req.Value); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, Ack{})
	return nil
}

func delValue(w http.ResponseWriter, r *http.Request, st kv.Store) error {
	st, err := storeOf(st)
	if err != nil {
		return err
	}
	if err := st.Delete(r.Context(), r.PathValue("name")); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, Ack{})
	return nil
}
