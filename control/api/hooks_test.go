package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/trigger"
)

const (
	prWorkflow = `on:
  pull_request:
  workflow_dispatch: {inputs: {level: {default: "3"}}}
jobs:
  a: {runs-on: linux, steps: [{run: "true"}]}
`
	forkPR = `{"action":"opened","repository":{"full_name":"o/r"},
"pull_request":{"head":{"ref":"f","sha":"s1","repo":{"full_name":"evil/r"}},"base":{"ref":"main"}}}`
)

var bg = context.Background()

func withHooks(t *testing.T) *fixture {
	t.Helper()
	f := withRegistry(t)
	f.srv.Hooks = trigger.StaticHooks{"gh": {Forge: "github", Secret: "s3cret"}}
	if code := f.do(t, writeTok, "PUT /api/v1/workflows/pr", WorkflowRequest{Source: prWorkflow}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	return f
}

// deliver posts a webhook without a token, signed with secret.
func (f *fixture) deliver(t *testing.T, forge, secret, body string, out any) int {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/v1/hooks/"+forge, strings.NewReader(body))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-GitHub-Delivery", "d1")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
	}
	return rec.Code
}

// A signed fork pull request queues an untrusted run of the registered
// workflow: event and payload stored, inputs at their defaults; only an
// untrusted-labelled worker leases it. A redelivery queues nothing.
func TestHookFires(t *testing.T) {
	f := withHooks(t)
	var rep HookReply
	if code := f.deliver(t, "github", "s3cret", forkPR, &rep); code != http.StatusOK || len(rep.Runs) != 1 {
		t.Fatal(code, rep)
	}
	run, err := f.srv.Store.GetRun(bg, rep.Runs[0])
	if err != nil || run.Event != "pull_request" || !run.Untrusted || run.Workflow != "pr" || run.Inputs["level"] != "3" ||
		!strings.Contains(string(run.Payload), `"sha":"s1"`) {
		t.Fatalf("%+v %v", run, err)
	}
	checkUntrustedRun(t, f, run.ID)
	var again HookReply
	if f.deliver(t, "github", "s3cret", forkPR, &again); len(again.Runs) != 1 || again.Runs[0] != run.ID {
		t.Fatal("redelivery:", again)
	}
	if runs, _ := f.srv.Store.ListRuns(bg, store.Filter{}); len(runs) != 1 {
		t.Fatal(len(runs))
	}
}

// checkUntrustedRun: the API shows the run's trigger; only an
// untrusted-labelled worker leases it.
func checkUntrustedRun(t *testing.T, f *fixture, id string) {
	t.Helper()
	var got RunJSON
	if f.do(t, readTok, "GET /api/v1/runs/"+id, nil, &got); got.Event != "pull_request" || !got.Untrusted {
		t.Fatalf("%+v", got)
	}
	if _, ok := f.srv.Queue.Lease("w", []string{sched.AnyLabel}); ok {
		t.Fatal("a plain worker leased an untrusted run")
	}
	if l, ok := f.srv.Queue.Lease("w", []string{"linux", sched.UntrustedLabel}); !ok || l.ID != id {
		t.Fatal(l, ok)
	}
}

func TestHookRefused(t *testing.T) {
	f := withHooks(t)
	var e Error
	if code := f.deliver(t, "github", "guess", forkPR, &e); code != http.StatusUnauthorized || e.Code != "bad-signature" {
		t.Fatal(code, e)
	}
	if code := f.deliver(t, "nope", "s3cret", forkPR, &e); code != http.StatusNotFound || e.Code != "unknown-forge" {
		t.Fatal(code, e)
	}
	if code := f.deliver(t, "github", "s3cret", strings.Repeat("x", maxBody+1), &e); code != http.StatusBadRequest {
		t.Fatal("big body:", code, e)
	}
	f.srv.Hooks = nil
	if code := f.deliver(t, "github", "s3cret", forkPR, &e); code != http.StatusNotFound || e.Code != "no-store" {
		t.Fatal(code, e)
	}
}

// Fire refuses what it can't run: no registry, unknown versions, broken
// or unplannable workflows, required inputs without defaults.
func TestFireRefusals(t *testing.T) {
	f := withRegistry(t)
	reg := f.srv.Workflows
	put := func(name, src string) {
		_, _ = reg.PutWorkflow(bg, store.Workflow{Name: name, Version: "v", Source: []byte(src), Created: time.Unix(1, 0)})
	}
	put("ok", "on: push\njobs:\n  a: {runs-on: x, steps: [{run: x}]}\n")
	put("broken", "on: [\n")
	put("cycle", "on: push\njobs:\n  a: {runs-on: x, needs: b, steps: [{run: x}]}\n  b: {runs-on: x, needs: a, steps: [{run: x}]}\n")
	put("required", "on: {workflow_dispatch: {inputs: {x: {required: true}}}}\njobs:\n  a: {runs-on: x, steps: [{run: x}]}\n")
	put("badgroup", "on: push\nconcurrency: ${{ nope( }}\njobs:\n  a: {runs-on: x, steps: [{run: x}]}\n")
	for _, name := range []string{"broken", "cycle", "required", "badgroup", "unknown"} {
		if err := f.srv.Fire(bg, trigger.Fire{ID: "x", Workflow: name, Version: "v"}); err == nil {
			t.Errorf("%s fired", name)
		}
	}
	if err := f.srv.Fire(bg, trigger.Fire{ID: "x", Workflow: "ok", Version: "v", Payload: map[string]any{"f": func() {}}}); err == nil {
		t.Error("a payload that isn't JSON fired")
	}
	f.srv.Workflows = nil
	if err := f.srv.Fire(bg, trigger.Fire{ID: "x", Workflow: "a"}); !errors.Is(err, ErrNoStore) {
		t.Error(err)
	}
}
