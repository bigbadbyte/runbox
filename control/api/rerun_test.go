package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/bigbadbyte/runbox/control/store"
)

// finish ends run1 with the given job states (build, test).
func (f *fixture) finish(t *testing.T, run store.State, build, test store.State) {
	t.Helper()
	_, err := f.srv.Store.UpdateRun(context.Background(), "run1", func(r *store.Run) error {
		r.State, r.Jobs[0].State, r.Jobs[1].State = run, build, test
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = f.srv.Queue.Cancel("run1")
}

func jobNames(r RunJSON) []string {
	var out []string
	for _, j := range r.Jobs {
		out = append(out, j.Name)
	}
	return out
}

// A re-run is a new queued run from the old one's source, inputs, priority
// and labels; it names the run it re-runs.
func TestRerun(t *testing.T) {
	f := newFixture(t)
	old := f.submit(t, SubmitRequest{Workflow: "ci", Source: wf, Inputs: map[string]string{"env": "prod"}, Priority: 3})
	f.finish(t, store.Succeeded, store.Succeeded, store.Succeeded)
	var run RunJSON
	if code := f.do(t, writeTok, "POST /api/v1/runs/run1/rerun", nil, &run); code != http.StatusCreated {
		t.Fatal(code, run)
	}
	same := run.Version == old.Version && run.Inputs["env"] == "prod" && slices.Equal(run.Labels, []string{"x"})
	if run.ID != "run2" || run.State != "queued" || run.RerunOf != "run1" || !same || !slices.Equal(jobNames(run), []string{"build", "test"}) {
		t.Fatalf("%+v", run)
	}
	checkRerunQueued(t, f)
}

func checkRerunQueued(t *testing.T, f *fixture) {
	t.Helper()
	stored, _ := f.srv.Store.GetRun(context.Background(), "run2")
	if stored.Priority != 3 || stored.Group != "deploy-prod" || string(stored.Source) != wf {
		t.Fatalf("%+v", stored)
	}
	if l, ok := f.srv.Queue.Lease("w", []string{"x"}); !ok || l.ID != "run2" {
		t.Fatal("not queued", l)
	}
}

// failed: only the jobs that didn't succeed, plus what they need.
func TestRerunFailed(t *testing.T) {
	f := newFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	f.finish(t, store.Failed, store.Succeeded, store.Failed)
	var run RunJSON
	if code := f.do(t, writeTok, "POST /api/v1/runs/run1/rerun", RerunRequest{Failed: true}, &run); code != http.StatusCreated ||
		!slices.Equal(jobNames(run), []string{"build", "test"}) {
		t.Fatal(code, run)
	}
	f2 := newFixture(t)
	f2.submit(t, SubmitRequest{Workflow: "ci", Source: wf + "  lint: {runs-on: x, steps: [{run: \"true\"}]}\n"})
	_, _ = f2.srv.Store.UpdateRun(context.Background(), "run1", func(r *store.Run) error {
		r.State = store.Failed
		for i := range r.Jobs {
			r.Jobs[i].State = map[bool]store.State{true: store.TimedOut, false: store.Succeeded}[r.Jobs[i].Name == "lint"]
		}
		return nil
	})
	if code := f2.do(t, writeTok, "POST /api/v1/runs/run1/rerun", RerunRequest{Failed: true}, &run); code != http.StatusCreated ||
		!slices.Equal(jobNames(run), []string{"lint"}) {
		t.Fatal(code, run)
	}
}

func TestRerunRefused(t *testing.T) {
	f := newFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	var e Error
	if code := f.do(t, writeTok, "POST /api/v1/runs/run1/rerun", nil, &e); code != http.StatusConflict || e.Code != "transition" {
		t.Fatal("not final:", code, e)
	}
	if code := f.do(t, writeTok, "POST /api/v1/runs/nope/rerun", nil, &e); code != http.StatusNotFound {
		t.Fatal("unknown:", code, e)
	}
	f.finish(t, store.Succeeded, store.Succeeded, store.Succeeded)
	if code := f.do(t, writeTok, "POST /api/v1/runs/run1/rerun", RerunRequest{Failed: true}, &e); code != http.StatusBadRequest {
		t.Fatal("nothing failed:", code, e)
	}
	if code := f.do(t, writeTok, "POST /api/v1/runs/run1/rerun", "{bad", &e); code != http.StatusBadRequest {
		t.Fatal("bad body:", code, e)
	}
	_, _ = f.srv.Store.UpdateRun(context.Background(), "run1", func(r *store.Run) error { r.Source = []byte("jobs: 1"); return nil })
	if code := f.do(t, writeTok, "POST /api/v1/runs/run1/rerun", nil, &e); code != http.StatusBadRequest {
		t.Fatal("bad source:", code, e)
	}
}
