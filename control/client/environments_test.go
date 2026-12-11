package client

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/env"
	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/worker"
	"github.com/bigbadbyte/runbox/run/exec"
)

const deploy = `on: workflow_dispatch
jobs:
  build: {runs-on: x, steps: [{run: "true"}]}
  deploy: {runs-on: x, needs: build, environment: prod, steps: [{run: "true"}]}
  stage: {runs-on: x, environment: main-only, steps: [{run: "true"}]}
`

// RFC 007 end to end over the API: the run waits for prod's reviewer;
// once approved a remote worker runs it, deploy with prod's values and
// stage refused (no ref may use main-only).
func TestRemoteEnvironment(t *testing.T) {
	user, work := envRemote(t)
	run, err := user.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: deploy})
	if err != nil || run.State != "waiting" || jobNamed(run, "stage").Refused == "" {
		t.Fatal(err, run)
	}
	seen, runner := tokenRunner()
	w := &worker.Worker{Name: "remote-1", Labels: []string{"x"}, Queue: work, Ledger: work, Runner: runner, Dir: t.TempDir(), Heartbeat: time.Millisecond}
	if ran, _ := w.Once(bg); ran {
		t.Fatal("a waiting run ran")
	}
	if run, err = user.Approve(bg, run.ID); err != nil || run.State != "queued" {
		t.Fatal(err, run)
	}
	if ran, err := w.Once(bg); !ran || err != nil {
		t.Fatal(ran, err)
	}
	if seen["build"] != "run" || seen["deploy"] != "prod" || len(seen) != 2 {
		t.Fatal(seen)
	}
	ranRefused(t, user, run.ID)
}

// envRemote is remote with prod (reviewer "me", its own TOKEN) and
// main-only environments.
func envRemote(t *testing.T) (user, work *Client) {
	user, work, srv := remote(t)
	srv.Environments = env.Static{"prod": {Reviewers: []string{"me"}}, "main-only": {Branches: []string{"main"}}}
	secrets := &kv.Layered{Store: &kv.Memory{}}
	_ = secrets.Set(bg, "TOKEN", "run")
	prod, _ := secrets.In(kv.Scope{Kind: kv.KindEnvironment, Name: "prod"})
	_ = prod.Set(bg, "TOKEN", "prod")
	srv.Secrets = secrets
	return user, work
}

// ranRefused: the run failed by its refused job, and can't be rejected now.
func ranRefused(t *testing.T, user *Client, id string) {
	t.Helper()
	got, _ := user.Run(bg, id)
	if got.State != "failed" || jobNamed(got, "stage").State != "failed" {
		t.Fatalf("%+v", got)
	}
	var e *Error
	if _, err := user.Reject(bg, id); !errors.As(err, &e) || e.Code != "transition" {
		t.Fatal(err)
	}
}

// tokenRunner records the TOKEN secret each instance gets.
func tokenRunner() (map[string]string, worker.RunnerFactory) {
	var mu sync.Mutex
	seen := map[string]string{}
	return seen, func(j worker.Job) (exec.Runner, error) {
		return exec.RunnerFunc(func(_ context.Context, in exec.Instance) exec.Outcome {
			mu.Lock()
			defer mu.Unlock()
			seen[in.Name] = in.SecretsOr(j.Secrets)["TOKEN"]
			return exec.Outcome{Result: exec.Success}
		}), nil
	}
}

func jobNamed(r api.RunJSON, name string) api.JobJSON {
	for _, j := range r.Jobs {
		if j.Name == name {
			return j
		}
	}
	return api.JobJSON{}
}
