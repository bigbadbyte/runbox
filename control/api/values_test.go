package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/kv"
)

const (
	varsTok    = "vars-token"
	secretsTok = "secrets-token"
	secretVal  = "hunter2-very-secret"
)

// valuesFixture has vars and secrets stores and tokens for them.
func valuesFixture(t *testing.T) *fixture {
	t.Helper()
	f := poolFixture(t)
	toks := f.srv.Auth.(Chain)[0].(Tokens)
	toks[HashToken(varsTok)] = Principal{Name: "ops", Scopes: []Scope{ScopeVarsRead, ScopeVarsWrite}}
	toks[HashToken(secretsTok)] = Principal{Name: "sec", Scopes: []Scope{ScopeSecrets}}
	f.srv.Vars, f.srv.Secrets = &kv.Memory{}, &kv.Memory{}
	f.h = f.srv.Handler()
	return f
}

// raw does a call and returns its reply body as text.
func (f *fixture) raw(t *testing.T, tok, call string, body any) (int, string) {
	t.Helper()
	var out json.RawMessage
	code := f.do(t, tok, call, body, &out)
	return code, string(out)
}

func TestVarsEndpoints(t *testing.T) {
	f := valuesFixture(t)
	if code := f.do(t, varsTok, "PUT /api/v1/vars/REGION", ValueRequest{Value: "eu"}, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	var vars VarsJSON
	if code := f.do(t, varsTok, "GET /api/v1/vars", nil, &vars); code != 200 || vars.Vars["REGION"] != "eu" {
		t.Fatal(code, vars)
	}
	var e Error
	if code := f.do(t, varsTok, "PUT /api/v1/vars/bad-name", ValueRequest{Value: "x"}, &e); code != 400 || e.Code != "bad-name" {
		t.Fatal(code, e)
	}
	if code := f.do(t, varsTok, "PUT /api/v1/vars/A", "{", &e); code != 400 {
		t.Fatal(code, e)
	}
	if code := f.do(t, varsTok, "DELETE /api/v1/vars/REGION", nil, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	vars = VarsJSON{}
	if f.do(t, varsTok, "GET /api/v1/vars", nil, &vars); len(vars.Vars) != 0 {
		t.Fatal(vars)
	}
	if code := f.do(t, readTok, "GET /api/v1/vars", nil, &e); code != 403 {
		t.Fatal("runs:read read vars:", code)
	}
}

// Secrets: write-only. No reply but /worker/values to their lease holder
// carries a value.
func TestSecretsNeverReturned(t *testing.T) {
	f := valuesFixture(t)
	if code := f.do(t, secretsTok, "PUT /api/v1/secrets/TOKEN", ValueRequest{Value: secretVal}, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	for _, c := range []struct{ tok, call string }{
		{secretsTok, "GET /api/v1/secrets"}, {varsTok, "GET /api/v1/vars"},
		{readTok, "GET /api/v1/runs"}, {secretsTok, "GET /api/v1/openapi.json"},
	} {
		if _, body := f.raw(t, c.tok, c.call, nil); strings.Contains(body, secretVal) {
			t.Fatal(c.call, "returned the secret:", body)
		}
	}
	var names NamesJSON
	if f.do(t, secretsTok, "GET /api/v1/secrets", nil, &names); !slices.Equal(names.Names, []string{"TOKEN"}) {
		t.Fatal(names)
	}
	var e Error
	if code := f.do(t, varsTok, "GET /api/v1/secrets", nil, &e); code != 403 {
		t.Fatal("vars token listed secrets:", code)
	}
	if code := f.do(t, secretsTok, "DELETE /api/v1/secrets/TOKEN", nil, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	names = NamesJSON{}
	if f.do(t, secretsTok, "GET /api/v1/secrets", nil, &names); len(names.Names) != 0 {
		t.Fatal(names)
	}
}

// Only the run's current lease holder reads its values.
func TestWorkerValues(t *testing.T) {
	f := valuesFixture(t)
	_ = f.srv.Secrets.Set(context.Background(), "TOKEN", secretVal)
	_ = f.srv.Vars.Set(context.Background(), "REGION", "eu")
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	reg := f.register(t, "r1", "x")
	l := leaseOnce(t, f, reg.Token)
	var e Error
	other := l
	other.Worker = "w1"
	if code := f.do(t, reg.Token, "POST /api/v1/worker/values", other, &e); code != 403 {
		t.Fatal("another runner's lease:", code)
	}
	stale := l
	stale.Attempt = 0
	if code := f.do(t, reg.Token, "POST /api/v1/worker/values", stale, &e); code != 409 || e.Code != "stale" {
		t.Fatal("a stale lease:", code, e)
	}
	var v ValuesJSON
	if code := f.do(t, reg.Token, "POST /api/v1/worker/values", l, &v); code != 200 || v.Secrets["TOKEN"] != secretVal ||
		v.Vars["REGION"] != "eu" {
		t.Fatal(code, v)
	}
	if code := f.do(t, secretsTok, "POST /api/v1/worker/values", l, &e); code != 403 {
		t.Fatal("secrets:write read values:", code)
	}
}

type brokenKV struct{ *kv.Memory }

var errVault = errors.New("vault sealed")

func (brokenKV) Get(context.Context, []string) (map[string]string, error) { return nil, errVault }
func (brokenKV) Names(context.Context) ([]string, error)                  { return nil, errVault }

func TestValuesNoStore(t *testing.T) {
	f := valuesFixture(t)
	f.srv.Vars, f.srv.Secrets = nil, nil
	for _, c := range []struct{ tok, call string }{
		{varsTok, "GET /api/v1/vars"}, {varsTok, "PUT /api/v1/vars/A"}, {varsTok, "DELETE /api/v1/vars/A"},
		{secretsTok, "GET /api/v1/secrets"}, {secretsTok, "PUT /api/v1/secrets/A"}, {secretsTok, "DELETE /api/v1/secrets/A"},
	} {
		var e Error
		if code := f.do(t, c.tok, c.call, ValueRequest{Value: "v"}, &e); code != http.StatusNotFound || e.Code != "no-store" {
			t.Error(c.call, code, e)
		}
	}
	f.srv.Vars, f.srv.Secrets = brokenKV{&kv.Memory{}}, brokenKV{&kv.Memory{}}
	for _, c := range []struct{ tok, call string }{{varsTok, "GET /api/v1/vars"}, {secretsTok, "GET /api/v1/secrets"}} {
		var e Error
		if code := f.do(t, c.tok, c.call, nil, &e); code != 500 {
			t.Error(c.call, code, e)
		}
	}
}

// ?scope=workflow:<name> reaches that scope's values; the global ones stay
// apart. Bad scopes are 400; a store without scopes answers 404 no-scopes.
func TestValuesScoped(t *testing.T) {
	f := valuesFixture(t)
	f.srv.Secrets = &kv.Layered{Store: &kv.Memory{}}
	if code := f.do(t, secretsTok, "PUT /api/v1/secrets/T?scope=workflow:ci", ValueRequest{Value: "x"}, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	var names NamesJSON
	if f.do(t, secretsTok, "GET /api/v1/secrets?scope=workflow:ci", nil, &names); len(names.Names) != 1 {
		t.Fatal(names)
	}
	if f.do(t, secretsTok, "GET /api/v1/secrets", nil, &names); len(names.Names) != 0 {
		t.Fatal("scoped secret listed globally:", names)
	}
	if code := f.do(t, secretsTok, "DELETE /api/v1/secrets/T?scope=workflow:ci", nil, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	for call, want := range map[string]string{
		"GET /api/v1/secrets?scope=team:x":   "bad-scope",
		"GET /api/v1/secrets?scope=workflow": "bad-scope",
		"GET /api/v1/vars?scope=workflow:ci": "no-scopes",
	} {
		var e Error
		if f.do(t, varsTokFor(call), call, nil, &e); e.Code != want {
			t.Error(call, e)
		}
	}
}

func varsTokFor(call string) string {
	if strings.Contains(call, "/vars") {
		return varsTok
	}
	return secretsTok
}
