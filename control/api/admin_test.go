package api

import (
	"context"
	"testing"
)

const adminTok = "admin-token"

// fakeTokens is a TokenStore over a Tokens map (tokentest.Memory would
// import this package).
type fakeTokens struct {
	Tokens
	err error
}

func (f *fakeTokens) List(context.Context) ([]TokenInfo, error) {
	var out []TokenInfo
	for _, p := range f.Tokens {
		out = append(out, TokenInfo{Name: p.Name, Scopes: p.Scopes})
	}
	return out, f.err
}

func (f *fakeTokens) Issue(_ context.Context, name string, scopes []Scope) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if name == "" {
		return "", ErrBadToken
	}
	for _, p := range f.Tokens {
		if p.Name == name {
			return "", ErrTokenExists
		}
	}
	f.Tokens[HashToken("tok-"+name)] = Principal{Name: name, Scopes: scopes}
	return "tok-" + name, nil
}

func (f *fakeTokens) Revoke(_ context.Context, name string) error {
	for h, p := range f.Tokens {
		if p.Name == name {
			delete(f.Tokens, h)
		}
	}
	return f.err
}

// adminFixture has pools, an admin token and a token store in Auth.
func adminFixture(t *testing.T) (*fixture, *fakeTokens) {
	t.Helper()
	f := poolFixture(t)
	ts := &fakeTokens{Tokens: Tokens{HashToken(adminTok): {Name: "root", Scopes: []Scope{ScopeAdmin}}}}
	f.srv.Tokens = ts
	f.srv.Auth = append(f.srv.Auth.(Chain), ts)
	f.h = f.srv.Handler()
	return f, ts
}

// Pools list their runners; a runner is revoked by pool and ID.
func TestAdminPools(t *testing.T) {
	f, _ := adminFixture(t)
	var pl PoolList
	if code := f.do(t, adminTok, "GET /api/v1/admin/pools", nil, &pl); code != 200 || pl.Pools == nil || len(pl.Pools) != 0 {
		t.Fatal(code, pl)
	}
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	reg := f.register(t, "r1", "x")
	f.register(t, "r2", "x")
	leaseOnce(t, f, reg.Token)
	if f.do(t, adminTok, "GET /api/v1/admin/pools", nil, &pl); len(pl.Pools) != 1 || pl.Pools[0].Name != "daemon" ||
		len(pl.Pools[0].Runners) != 2 || pl.Pools[0].Runners[0].Run != "run1" {
		t.Fatalf("%+v", pl)
	}
	if code := f.do(t, adminTok, "DELETE /api/v1/admin/pools/daemon/runners/"+reg.ID, nil, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	if f.do(t, adminTok, "GET /api/v1/admin/pools", nil, &pl); len(pl.Pools[0].Runners) != 1 {
		t.Fatalf("%+v", pl)
	}
	checkNoPools(t, f)
}

// Without the admin scope: 403; without pools: 404.
func checkNoPools(t *testing.T, f *fixture) {
	t.Helper()
	var e Error
	if code := f.do(t, readTok, "GET /api/v1/admin/pools", nil, &e); code != 403 {
		t.Fatal("no admin scope:", code)
	}
	f.srv.Runners = nil
	f.h = f.srv.Handler()
	for _, call := range []string{"GET /api/v1/admin/pools", "DELETE /api/v1/admin/pools/p/runners/x"} {
		if code := f.do(t, adminTok, call, nil, &e); code != 404 {
			t.Error(call, code)
		}
	}
}

// Workers lists who holds which run.
func TestAdminWorkers(t *testing.T) {
	f, _ := adminFixture(t)
	var wl WorkerList
	if code := f.do(t, adminTok, "GET /api/v1/admin/workers", nil, &wl); code != 200 || wl.Leases == nil || len(wl.Leases) != 0 {
		t.Fatal(code, wl)
	}
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	l := f.leaseRun(t)
	if f.do(t, adminTok, "GET /api/v1/admin/workers", nil, &wl); len(wl.Leases) != 1 ||
		wl.Leases[0] != (WorkerLease{Worker: "w1", Run: l.ID, Workflow: "ci", Attempt: l.Attempt, Expires: wl.Leases[0].Expires}) {
		t.Fatalf("%+v", wl)
	}
}

// Tokens are listed (names and scopes), issued once by name, and revoked.
func TestAdminTokens(t *testing.T) {
	f, ts := adminFixture(t)
	var rep TokenReply
	if code := f.do(t, adminTok, "POST /api/v1/admin/tokens", TokenRequest{Name: "ci", Scopes: []Scope{ScopeRead}}, &rep); code != 201 ||
		rep.Token == "" || rep.Name != "ci" {
		t.Fatal(code, rep)
	}
	var runs RunList
	if code := f.do(t, rep.Token, "GET /api/v1/runs", nil, &runs); code != 200 {
		t.Fatal("the new token:", code)
	}
	var tl TokenList
	if f.do(t, adminTok, "GET /api/v1/admin/tokens", nil, &tl); len(tl.Tokens) != 2 {
		t.Fatalf("%+v", tl)
	}
	checkTokenRefusals(t, f)
	if code := f.do(t, adminTok, "DELETE /api/v1/admin/tokens/ci", nil, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	if code := f.do(t, rep.Token, "GET /api/v1/runs", nil, &runs); code != 401 {
		t.Fatal("revoked token:", code)
	}
	ts.err = errDisk
	var e Error
	for _, call := range []string{"GET /api/v1/admin/tokens", "POST /api/v1/admin/tokens", "DELETE /api/v1/admin/tokens/x"} {
		if code := f.do(t, adminTok, call, TokenRequest{Name: "x", Scopes: []Scope{ScopeRead}}, &e); code != 500 {
			t.Error(call, code)
		}
	}
	f.srv.Tokens = nil
	f.h = f.srv.Handler()
	for _, call := range []string{"GET /api/v1/admin/tokens", "POST /api/v1/admin/tokens", "DELETE /api/v1/admin/tokens/x"} {
		if f.do(t, adminTok, call, TokenRequest{}, &e); e.Code != "no-store" {
			t.Error(call, e)
		}
	}
}

func checkTokenRefusals(t *testing.T, f *fixture) {
	t.Helper()
	for want, req := range map[string]any{
		"token-exists": TokenRequest{Name: "ci", Scopes: []Scope{ScopeRead}},
		"bad-token":    TokenRequest{Scopes: []Scope{ScopeRead}},
		"":             "not an object",
	} {
		var e Error
		if f.do(t, adminTok, "POST /api/v1/admin/tokens", req, &e); e.Code != want {
			t.Error(want, e)
		}
	}
}
