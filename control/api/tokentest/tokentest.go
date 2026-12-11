// Package tokentest has the contract every api.TokenStore meets and an
// in-memory one for tests.
package tokentest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/control/api"
)

// Memory is an api.TokenStore in memory; it accepts any scope.
type Memory struct {
	mu   sync.Mutex
	toks api.Tokens
}

func (m *Memory) Authenticate(r *http.Request) (api.Principal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.toks.Authenticate(r)
}

func (m *Memory) List(context.Context) ([]api.TokenInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []api.TokenInfo{}
	for _, p := range m.toks {
		out = append(out, api.TokenInfo{Name: p.Name, Scopes: p.Scopes})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Memory) Issue(_ context.Context, name string, scopes []api.Scope) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if name == "" || strings.ContainsAny(name, " \t\n") || len(scopes) == 0 {
		return "", api.ErrBadToken
	}
	for _, p := range m.toks {
		if p.Name == name {
			return "", api.ErrTokenExists
		}
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	tok := "mem_" + hex.EncodeToString(b)
	if m.toks == nil {
		m.toks = api.Tokens{}
	}
	m.toks[api.HashToken(tok)] = api.Principal{Name: name, Scopes: slices.Clone(scopes)}
	return tok, nil
}

func (m *Memory) Revoke(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for h, p := range m.toks {
		if p.Name == name {
			delete(m.toks, h)
		}
	}
	return nil
}

var bg = context.Background()

// T is what the checks need of a *testing.T.
type T interface {
	Helper()
	Fatal(args ...any)
}

// Contract checks st, which starts with no tokens; bad is a scope st
// refuses ("": st accepts any).
func Contract(t T, st api.TokenStore, bad api.Scope) {
	t.Helper()
	tok, err := st.Issue(bg, "ops", []api.Scope{api.ScopeRead, api.ScopeAdmin})
	if err != nil || tok == "" {
		t.Fatal(tok, err)
	}
	if p, err := auth(st, tok); err != nil || p.Name != "ops" || !slices.Equal(p.Scopes, []api.Scope{api.ScopeRead, api.ScopeAdmin}) {
		t.Fatal(p, err)
	}
	if _, err := st.Issue(bg, "ci", []api.Scope{api.ScopeWrite}); err != nil {
		t.Fatal(err)
	}
	if l, err := st.List(bg); err != nil || len(l) != 2 || l[0].Name != "ci" || l[1].Name != "ops" {
		t.Fatal(l, err)
	}
	checkRefused(t, st, bad)
	checkRevoke(t, st, tok)
}

// checkRevoke revokes ops (tok) and an unknown name; ci stays.
func checkRevoke(t T, st api.TokenStore, tok string) {
	t.Helper()
	if err := st.Revoke(bg, "ops"); err != nil {
		t.Fatal(err)
	}
	if err := st.Revoke(bg, "nobody"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth(st, tok); !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatal("a revoked token still works:", err)
	}
	if l, _ := st.List(bg); len(l) != 1 || l[0].Name != "ci" {
		t.Fatal(l)
	}
}

func checkRefused(t T, st api.TokenStore, bad api.Scope) {
	t.Helper()
	if _, err := st.Issue(bg, "ops", []api.Scope{api.ScopeRead}); !errors.Is(err, api.ErrTokenExists) {
		t.Fatal(err)
	}
	for _, name := range []string{"", "two words"} {
		if _, err := st.Issue(bg, name, []api.Scope{api.ScopeRead}); !errors.Is(err, api.ErrBadToken) {
			t.Fatal(name, err)
		}
	}
	if _, err := st.Issue(bg, "none", nil); !errors.Is(err, api.ErrBadToken) {
		t.Fatal(err)
	}
	if bad != "" {
		if _, err := st.Issue(bg, "bad", []api.Scope{bad}); !errors.Is(err, api.ErrBadToken) {
			t.Fatal(err)
		}
	}
	if _, err := auth(st, "rbx_unknown"); !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatal(err)
	}
}

func auth(a api.Auth, tok string) (api.Principal, error) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return a.Authenticate(r)
}
