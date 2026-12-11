package client

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/worker"
	"github.com/bigbadbyte/runbox/run/exec"
)

// An operator sets vars and secrets; a remote worker's runner gets them.
func TestValues(t *testing.T) {
	srv := &api.Server{Store: store.NewMemory(), Queue: sched.New(clock{}, time.Minute), Vars: &kv.Memory{}, Secrets: &kv.Layered{Store: &kv.Memory{}},
		Auth: api.Tokens{
			api.HashToken("tok"):  {Name: "me", Scopes: []api.Scope{api.ScopeWrite, api.ScopeVarsRead, api.ScopeVarsWrite, api.ScopeSecrets}},
			api.HashToken("work"): {Name: "host", Scopes: []api.Scope{api.ScopeWork}},
		}}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	user, work := &Client{Base: hs.URL, Token: "tok"}, &Client{Base: hs.URL, Token: "work"}
	ciSecrets := Values{Secrets, "workflow:ci"}
	for _, c := range []struct {
		v        Values
		name, vl string
	}{{Values{Store: Vars}, "REGION", "eu"}, {Values{Store: Secrets}, "TOKEN", "s3cret"}, {Values{Store: Secrets}, "OLD", "x"},
		{ciSecrets, "TOKEN", "ci-s3cret"}} {
		if err := user.SetValue(bg, c.v, c.name, c.vl); err != nil {
			t.Fatal(err)
		}
	}
	if err := user.DeleteValue(bg, Values{Store: Secrets}, "OLD"); err != nil {
		t.Fatal(err)
	}
	checkRefused(t, user)
	checkListed(t, user)
	if _, err := user.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf}); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	runner := func(j worker.Job) (exec.Runner, error) {
		got = j.Secrets
		return exec.RunnerFunc(func(context.Context, exec.Instance) exec.Outcome { return exec.Outcome{Result: exec.Success} }), nil
	}
	w := &worker.Worker{Name: "w", Labels: []string{"x"}, Queue: work, Ledger: work, Runner: runner, Dir: t.TempDir()}
	if ran, err := w.Once(bg); !ran || err != nil || got["TOKEN"] != "ci-s3cret" {
		t.Fatal(ran, err, got)
	}
}

func checkListed(t *testing.T, user *Client) {
	t.Helper()
	if v, err := user.Vars(bg, ""); err != nil || v["REGION"] != "eu" {
		t.Fatal(v, err)
	}
	if n, err := user.SecretNames(bg, ""); err != nil || !slices.Equal(n, []string{"TOKEN"}) {
		t.Fatal(n, err)
	}
	if n, err := user.SecretNames(bg, "workflow:ci"); err != nil || !slices.Equal(n, []string{"TOKEN"}) {
		t.Fatal(n, err)
	}
}

// Bad names and scopes, and scopes of a store without them, are refused.
func checkRefused(t *testing.T, user *Client) {
	t.Helper()
	if err := user.SetValue(bg, Values{Store: Vars}, "no-good", "x"); !errors.Is(err, kv.ErrName) {
		t.Fatal(err)
	}
	if err := user.SetValue(bg, Values{Secrets, "team:x"}, "A", "x"); !errors.Is(err, kv.ErrScope) {
		t.Fatal(err)
	}
	if _, err := user.Vars(bg, "workflow:ci"); !errors.Is(err, kv.ErrNoScopes) {
		t.Fatal(err)
	}
}
