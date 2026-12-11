package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/bigbadbyte/runbox/control/sched"
)

// Scope is a permission a token carries.
type Scope string

const (
	ScopeRead  Scope = "runs:read"  // list and read runs and their events
	ScopeWrite Scope = "runs:write" // submit and cancel runs
	// ScopeWork lets a remote worker lease runs and write what it holds
	// (state, events); give it to worker hosts only.
	ScopeWork Scope = "workers:run"
	// ScopePool lets a runner pool (the host daemon's runbox driver)
	// register and revoke single-use runners and read its demand.
	ScopePool Scope = "pools:run"
	// Vars and secrets (RFC 005 design 7). ScopeSecrets sets, deletes and
	// lists secrets by name; no scope reads a secret's value back.
	ScopeVarsRead  Scope = "vars:read"
	ScopeVarsWrite Scope = "vars:write"
	ScopeSecrets   Scope = "secrets:write"
	// ScopeAdmin manages the server (RFC 009 slice 8): lists pools and
	// workers, revokes runners, issues and revokes tokens (of any scope).
	ScopeAdmin Scope = "admin"
)

var (
	ErrUnauthenticated = errors.New("api: no valid token")
	ErrForbidden       = errors.New("api: token lacks the scope")
)

// Principal is who made a request.
type Principal struct {
	Name   string
	Scopes []Scope
	// Runner: a pool's single-use runner; it leases as Name with Labels
	// and Capacity only, once (Runners.Bind).
	Runner   bool
	Labels   []string
	Capacity sched.Resources
}

// Has reports whether p carries s.
func (p Principal) Has(s Scope) bool {
	for _, x := range p.Scopes {
		if x == s {
			return true
		}
	}
	return false
}

// Auth is the authentication port (API tokens by default; OIDC later).
type Auth interface {
	Authenticate(r *http.Request) (Principal, error)
}

// Tokens authenticates "Authorization: Bearer <token>" against tokens kept
// as SHA-256 hashes (the plain token is never stored).
type Tokens map[string]Principal // hex sha256 of the token → principal

// HashToken is the key a token is kept under in Tokens.
func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (t Tokens) Authenticate(r *http.Request) (Principal, error) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		return Principal{}, ErrUnauthenticated
	}
	p, ok := t[HashToken(tok)]
	if !ok {
		return Principal{}, ErrUnauthenticated
	}
	return p, nil
}
