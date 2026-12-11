package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/exec"
)

// The run's vars reach its expressions (the vars context); its secrets
// reach the runner.
func TestValues(t *testing.T) {
	var region any
	f := newFixture(t, func(_ context.Context, in exec.Instance) exec.Outcome {
		region = in.Contexts["vars"].(map[string]any)["REGION"]
		return exec.Outcome{Result: exec.Success}
	})
	vars, secrets := &kv.Memory{}, &kv.Memory{}
	_ = vars.Set(bg, "REGION", "eu")
	_ = secrets.Set(bg, "TOKEN", "s3cret")
	f.w.Ledger = ledger.Local{Store: f.st, Queue: f.q, Vars: vars, Secrets: secrets}
	inner := f.w.Runner
	var got map[string]string
	f.w.Runner = func(j Job) (exec.Runner, error) { got = j.Secrets; return inner(j) }
	f.submit(t, "r1", wf)
	if _, err := f.w.Once(bg); err != nil || region != "eu" || got["TOKEN"] != "s3cret" {
		t.Fatal(err, region, got)
	}
}

type sealedKV struct{ *kv.Memory }

var errSealed = errors.New("vault sealed")

func (sealedKV) Get(context.Context, []string) (map[string]string, error) { return nil, errSealed }

// Values that can't be read fail the run before any job runs.
func TestValuesFault(t *testing.T) {
	f := newFixture(t, func(context.Context, exec.Instance) exec.Outcome {
		t.Error("ran without its values")
		return exec.Outcome{Result: exec.Success}
	})
	f.w.Ledger = ledger.Local{Store: f.st, Queue: f.q, Secrets: sealedKV{&kv.Memory{}}}
	f.submit(t, "r1", wf)
	if _, err := f.w.Once(bg); !errors.Is(err, errSealed) {
		t.Fatal(err)
	}
	evs, _ := f.st.Events(bg, "r1", 0, 0)
	if r, _ := f.st.GetRun(bg, "r1"); r.State != store.Failed || !strings.Contains(string(evs[len(evs)-1].Data), "vault sealed") {
		t.Fatal(r.State, evs)
	}
}

// A triggered run's event and payload reach the github context; the
// payload can't override what the worker sets.
func TestGithubContext(t *testing.T) {
	var gh map[string]any
	f := newFixture(t, func(_ context.Context, in exec.Instance) exec.Outcome {
		gh = in.Contexts["github"].(map[string]any)
		return exec.Outcome{Result: exec.Success}
	})
	f.submit(t, "r1", wf)
	_, _ = f.st.UpdateRun(bg, "r1", func(r *store.Run) error {
		r.Event, r.Payload = "schedule", []byte(`{"schedule":"0 * * * *","run_id":"evil","ref":"refs/heads/main"}`)
		return nil
	})
	if _, err := f.w.Once(bg); err != nil || gh["event_name"] != "schedule" || gh["schedule"] != "0 * * * *" ||
		gh["run_id"] != "r1" || gh["ref"] != "refs/heads/main" {
		t.Fatal(err, gh)
	}
	f.submit(t, "r2", wf)
	_, _ = f.st.UpdateRun(bg, "r2", func(r *store.Run) error { r.Payload = []byte(`[1]`); return nil })
	if _, err := f.w.Once(bg); err == nil || gh["event_name"] != "schedule" {
		t.Fatal("a bad payload ran:", err)
	}
	f.submit(t, "r3", wf)
	if _, err := f.w.Once(bg); err != nil || gh["event_name"] != "workflow_dispatch" {
		t.Fatal(err, gh)
	}
}
