package exec

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// RFC 007: a job's own values (an environment's vars and secrets) replace
// the run's for that job only, in its if:, matrix and instances.
func TestJobValues(t *testing.T) {
	src := `on: push
jobs:
  deploy:
    runs-on: x
    if: vars.where == 'prod'
    steps: [{run: a}]
  build:
    runs-on: x
    if: vars.where == 'run'
    steps: [{run: a}]
`
	var mu sync.Mutex
	got := map[string]Instance{}
	r := RunnerFunc(func(_ context.Context, in Instance) Outcome {
		mu.Lock()
		got[in.Name] = in
		mu.Unlock()
		return Outcome{Result: Success}
	})
	cfg := Config{Runner: r, Contexts: map[string]any{"vars": map[string]any{"where": "run"}},
		Jobs: map[string]JobValues{"deploy": {Contexts: map[string]any{"vars": map[string]any{"where": "prod"}},
			Secrets: map[string]string{"TOKEN": "p"}}}}
	rep := Run(context.Background(), planOf(t, src), cfg)
	if rep.Result != Success || len(got) != 2 {
		t.Fatal(results(rep))
	}
	if d := got["deploy"]; d.SecretsOr(nil)["TOKEN"] != "p" || d.Contexts["vars"].(map[string]any)["where"] != "prod" {
		t.Fatalf("%+v", d)
	}
	def := map[string]string{"TOKEN": "run"}
	if b := got["build"]; b.Secrets != nil || b.SecretsOr(def)["TOKEN"] != "run" {
		t.Fatalf("%+v", b)
	}
}

// A refused job fails without running; what needs it is skipped; the
// rest of the run goes on.
func TestJobRefused(t *testing.T) {
	src := `on: push
jobs:
  deploy: {runs-on: x, steps: [{run: a}]}
  after: {runs-on: x, needs: deploy, steps: [{run: a}]}
  other: {runs-on: x, steps: [{run: a}]}
`
	f := newFake()
	refuse := errors.New("environment prod: not allowed")
	rep := run(t, src, f, Config{Jobs: map[string]JobValues{"deploy": {Refuse: refuse}}})
	if rep.Result != Failure || f.ranSorted() != "other" || !errors.Is(rep.Job("deploy").Err, refuse) {
		t.Fatal(results(rep), f.ranSorted())
	}
	if rep.Job("after").Result != Skipped {
		t.Fatal(results(rep))
	}
}
