package api

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/bigbadbyte/runbox/control/env"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

const opsTok = "ops-token"

const deployWf = `on: workflow_dispatch
jobs:
  build: {runs-on: x, steps: [{run: "true"}]}
  deploy: {runs-on: x, needs: build, environment: prod, steps: [{run: "true"}]}
`

// envFixture: prod wants the "ops" principal's approval; main-only only
// lets main deploy.
func envFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.srv.Auth.(Tokens)[HashToken(opsTok)] = Principal{Name: "ops", Scopes: []Scope{ScopeRead, ScopeWrite}}
	f.srv.Auth.(Tokens)[HashToken(adminTok)] = Principal{Name: "root", Scopes: []Scope{ScopeWrite, ScopeAdmin}}
	f.srv.Environments = env.Static{"prod": {Reviewers: []string{"ops"}}, "main-only": {Branches: []string{"main"}}}
	return f
}

func (f *fixture) leasable(t *testing.T) bool {
	t.Helper()
	_, ok := f.srv.Queue.Lease("w", []string{"x"})
	return ok
}

// RFC 007: a run using an environment with reviewers waits, unqueued,
// until a reviewer (or an admin) approves it.
func TestApprove(t *testing.T) {
	f := envFixture(t)
	run := f.submit(t, SubmitRequest{Workflow: "ci", Source: deployWf})
	if run.State != "waiting" || run.Jobs[1].Environment != "prod" || run.Jobs[0].Environment != "" || f.leasable(t) {
		t.Fatalf("%+v", run)
	}
	var e Error
	if code := f.do(t, writeTok, "POST /api/v1/runs/"+run.ID+"/approve", nil, &e); code != 403 || e.Code != "not-reviewer" {
		t.Fatal("a non-reviewer approved:", code, e)
	}
	if code := f.do(t, opsTok, "POST /api/v1/runs/"+run.ID+"/approve", nil, &run); code != 200 || run.State != "queued" {
		t.Fatal(code, run)
	}
	if !f.leasable(t) {
		t.Fatal("an approved run isn't queued")
	}
	approveAgain(t, f, run.ID)
}

// approveAgain: an approved run and an unknown one can't be approved.
func approveAgain(t *testing.T, f *fixture, id string) {
	t.Helper()
	var e Error
	if code := f.do(t, opsTok, "POST /api/v1/runs/"+id+"/approve", nil, &e); code != 409 || e.Code != "transition" {
		t.Fatal("approved twice:", code, e)
	}
	if code := f.do(t, opsTok, "POST /api/v1/runs/nope/approve", nil, &e); code != 404 {
		t.Fatal(code, e)
	}
	var got EventList
	f.do(t, readTok, "GET /api/v1/runs/"+id+"/events", nil, &got)
	if len(got.Events) < 2 || string(got.Events[0].Data) != `{"state":"waiting"}` || string(got.Events[1].Data) != `{"state":"queued"}` {
		t.Fatalf("%+v", got.Events)
	}
}

// A rejected run fails with its jobs; an admin may reject.
func TestReject(t *testing.T) {
	f := envFixture(t)
	run := f.submit(t, SubmitRequest{Workflow: "ci", Source: deployWf})
	if code := f.do(t, adminTok, "POST /api/v1/runs/"+run.ID+"/reject", nil, &run); code != 200 || run.State != "failed" ||
		run.Jobs[0].State != "failed" || run.Finished == nil {
		t.Fatal(code, run)
	}
	if f.leasable(t) {
		t.Fatal("a rejected run was queued")
	}
}

// A waiting run can be cancelled (it was never queued).
func TestCancelWaiting(t *testing.T) {
	f := envFixture(t)
	run := f.submit(t, SubmitRequest{Workflow: "ci", Source: deployWf})
	if code := f.do(t, writeTok, "POST /api/v1/runs/"+run.ID+"/cancel", nil, &run); code != 200 || run.State != "cancelled" {
		t.Fatal(code, run)
	}
}

// A job whose environment doesn't allow the run's ref is refused (it
// fails on the worker without running); the rest of the run is queued.
func TestRefused(t *testing.T) {
	f := envFixture(t)
	src := `on: workflow_dispatch
jobs:
  a: {runs-on: x, environment: main-only, steps: [{run: "true"}]}
  b: {runs-on: x, environment: {name: "${{ fromJSON('x') }}"}, steps: [{run: "true"}]}
  c: {runs-on: x, environment: "${{ github.workflow }}", steps: [{run: "true"}]}
`
	run := f.submit(t, SubmitRequest{Workflow: "ci", Source: src})
	if run.State != "queued" || run.Jobs[0].Refused != "ref (none) may not use it" || run.Jobs[1].Refused == "" ||
		run.Jobs[2].Refused != "" {
		t.Fatalf("%+v", run)
	}
}

type failingEnvs struct{}

var errEnvs = errors.New("environments unreadable")

func (failingEnvs) Get(context.Context, string) (env.Rules, error) { return env.Rules{}, errEnvs }

// The rules check the trigger's ref; rules that can't be read fail the
// submission and the review.
func TestGuard(t *testing.T) {
	f := envFixture(t)
	wf, _ := spec.Parse("ci", []byte(`on: push
jobs:
  a: {runs-on: x, environment: main-only, steps: [{run: "true"}]}
  b: {runs-on: x, environment: "", steps: [{run: "true"}]}
`))
	p, _ := plan.New(wf)
	for ref, refused := range map[string]string{"refs/heads/main": "", "refs/heads/dev": `ref "refs/heads/dev" may not use it`} {
		run := store.Run{Event: "push", Payload: []byte(`{"ref":"` + ref + `"}`), Jobs: make([]store.Job, 2)}
		if err := f.srv.guard(bg, &run, p); err != nil || run.Jobs[0].Refused != refused || run.Jobs[1].Environment != "" {
			t.Fatal(ref, err, run.Jobs)
		}
	}
	f.srv.Environments = nil
	run := store.Run{Jobs: make([]store.Job, 2)}
	if err := f.srv.guard(bg, &run, p); err != nil || run.Jobs[0].Environment != "main-only" || run.Jobs[0].Refused != "" {
		t.Fatal(err, run.Jobs)
	}
	f = envFixture(t)
	waiting := f.submit(t, SubmitRequest{Workflow: "ci", Source: deployWf})
	f.srv.Environments = failingEnvs{}
	var e Error
	if code := f.do(t, writeTok, "POST /api/v1/runs", SubmitRequest{Workflow: "ci", Source: deployWf}, &e); code != 500 {
		t.Fatal(code, e)
	}
	if code := f.do(t, opsTok, "POST /api/v1/runs/"+waiting.ID+"/reject", nil, &e); code != http.StatusInternalServerError {
		t.Fatal(code, e)
	}
}
