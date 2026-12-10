package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/spec"
)

func TestSubmitAndRead(t *testing.T) {
	f := newFixture(t)
	run := f.submit(t, SubmitRequest{Workflow: "ci", Source: wf, Inputs: map[string]string{"env": "prod"}, Priority: 3})
	if run.ID != "run1" || run.State != "queued" || len(run.Jobs) != 2 || run.Jobs[0].Steps != 2 || run.Inputs["env"] != "prod" ||
		len(run.Version) != 64 || run.Finished != nil || !slices.Equal(run.Labels, []string{"x"}) {
		t.Fatalf("%+v", run)
	}
	checkLabelled(t, f.srv.Queue)
	var got RunJSON
	if code := f.do(t, readTok, "GET /api/v1/runs/run1", nil, &got); code != 200 || got.ID != "run1" {
		t.Fatal(code, got)
	}
}

func checkLabelled(t *testing.T, q *sched.Queue) {
	t.Helper()
	if _, ok := q.Lease("w", nil); ok {
		t.Fatal("leased without its runs-on label")
	}
	if l, ok := q.Lease("w", []string{"x"}); !ok || l.ID != "run1" {
		t.Fatal("not queued", l)
	}
}

func TestList(t *testing.T) {
	f := newFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf, Inputs: map[string]string{"env": "prod"}})
	f.clock = f.clock.Add(time.Second)
	f.submit(t, SubmitRequest{Workflow: "other", Source: wf, Jobs: []string{"build"}})
	var list RunList
	if code := f.do(t, readTok, "GET /api/v1/runs?limit=1", nil, &list); code != 200 || len(list.Runs) != 1 || list.Runs[0].ID != "run2" {
		t.Fatal(code, list)
	}
	if f.do(t, readTok, "GET /api/v1/runs?workflow=ci&state=queued", nil, &list); len(list.Runs) != 1 || list.Runs[0].ID != "run1" {
		t.Fatal(list)
	}
	if f.do(t, readTok, "GET /api/v1/runs?workflow=none", nil, &list); list.Runs == nil || len(list.Runs) != 0 {
		t.Fatal(list)
	}
}

func TestEvents(t *testing.T) {
	f := newFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	_, _ = f.srv.Store.AppendEvents(context.Background(), "run1", store.Event{Job: "build", Type: "log", Data: []byte(`{"text":"hi"}`)})
	var evs EventList
	if code := f.do(t, readTok, "GET /api/v1/runs/run1/events", nil, &evs); code != 200 || len(evs.Events) != 2 || evs.Next != 2 ||
		evs.Events[0].Type != "state" || string(evs.Events[1].Data) != `{"text":"hi"}` {
		t.Fatal(code, evs)
	}
	if f.do(t, readTok, "GET /api/v1/runs/run1/events?after=1&limit=5", nil, &evs); len(evs.Events) != 1 || evs.Next != 2 {
		t.Fatal(evs)
	}
	if f.do(t, readTok, "GET /api/v1/runs/run1/events?after=2", nil, &evs); evs.Events == nil || evs.Next != 2 {
		t.Fatal(evs)
	}
}

func TestCancel(t *testing.T) {
	f := newFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	var run RunJSON
	if code := f.do(t, writeTok, "POST /api/v1/runs/run1/cancel", nil, &run); code != 200 || run.State != "cancelled" ||
		run.Jobs[1].State != "cancelled" || run.Finished == nil {
		t.Fatal(code, run)
	}
	if s, _ := f.srv.Queue.State("run1"); s != sched.Cancelled {
		t.Fatal(s)
	}
	var e Error
	if code := f.do(t, writeTok, "POST /api/v1/runs/run1/cancel", nil, &e); code != http.StatusConflict {
		t.Fatal(code, e)
	}
}

// A newer run of the same concurrency group cancels the pending one.
func TestSubmitConcurrencyGroup(t *testing.T) {
	f := newFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf, Inputs: map[string]string{"env": "prod"}}) // another group
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	states := ""
	for _, id := range []string{"run1", "run2", "run3", "run4"} {
		var r RunJSON
		f.do(t, readTok, "GET /api/v1/runs/"+id, nil, &r)
		states += r.State + " "
	}
	if states != "queued cancelled queued queued " {
		t.Fatal(states)
	}
}

func TestBadRequests(t *testing.T) {
	f := newFixture(t)
	for name, c := range map[string]struct {
		body any
		want string
	}{
		"not json":      {"{", "body:"},
		"unknown field": {`{"workflow":"x","source":"y","extra":1}`, "unknown field"},
		"too big":       {`{"source":"` + strings.Repeat("x", maxBody) + `"}`, "too large"},
		"empty":         {SubmitRequest{}, "required"},
		"parse":         {SubmitRequest{Workflow: "ci", Source: "jobs: 1"}, "workflow has errors"},
		"job":           {SubmitRequest{Workflow: "ci", Source: wf, Jobs: []string{"nope"}}, "nope"},
		"input":         {SubmitRequest{Workflow: "ci", Source: wf, Inputs: map[string]string{"env": "x"}}, "input env"},
		"group":         {SubmitRequest{Workflow: "ci", Source: strings.Replace(wf, "inputs.env }}", "fromJSON('x') }}", 1)}, "fromJSON"},
	} {
		var e Error
		code := f.do(t, writeTok, "POST /api/v1/runs", c.body, &e)
		if code != http.StatusBadRequest || !strings.Contains(e.Error+strings.Join(e.Details, ""), c.want) {
			t.Errorf("%s: %d %+v", name, code, e)
		}
	}
	for _, q := range []string{"/api/v1/runs?limit=x", "/api/v1/runs/x/events?after=-1", "/api/v1/runs/x/events?limit=y"} {
		if code := f.do(t, readTok, "GET "+q, nil, &Error{}); code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, code)
		}
	}
	for _, p := range []string{"/api/v1/runs/zz", "/api/v1/runs/zz/events"} {
		if code := f.do(t, readTok, "GET "+p, nil, &Error{}); code != http.StatusNotFound {
			t.Errorf("%s: %d", p, code)
		}
	}
	if code := f.do(t, writeTok, "POST /api/v1/runs/zz/cancel", nil, &Error{}); code != http.StatusNotFound {
		t.Error(code)
	}
}

// failing is a store whose calls fail after ok successful ones.
type failing struct {
	store.Store
	fail string
}

var errDisk = errors.New("disk on fire")

func (s failing) CreateRun(ctx context.Context, r store.Run) error {
	if s.fail == "create" {
		return errDisk
	}
	return s.Store.CreateRun(ctx, r)
}

func (s failing) ListRuns(ctx context.Context, f store.Filter) ([]store.Run, error) {
	return nil, errDisk
}

func (s failing) AppendEvents(ctx context.Context, run string, evs ...store.Event) (int64, error) {
	if s.fail == "append" {
		return 0, errDisk
	}
	return s.Store.AppendEvents(ctx, run, evs...)
}

func (s failing) UpdateRun(ctx context.Context, id string, fn func(*store.Run) error) (store.Run, error) {
	if s.fail == "update" {
		return store.Run{}, errDisk
	}
	return s.Store.UpdateRun(ctx, id, fn)
}

// Internal errors are 500 with no detail (it could leak internals).
func TestInternalErrors(t *testing.T) {
	for _, fail := range []string{"create", "append", "update"} {
		f := newFixture(t)
		f.srv.Store = failing{store.NewMemory(), fail}
		f.h = f.srv.Handler()
		if fail == "update" {
			f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
			f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
			var e Error
			if code := f.do(t, writeTok, "POST /api/v1/runs", SubmitRequest{Workflow: "ci", Source: wf}, &e); code != 500 {
				t.Errorf("group cancel with %s failing: %d", fail, code)
			}
			continue
		}
		var e Error
		if code := f.do(t, writeTok, "POST /api/v1/runs", SubmitRequest{Workflow: "ci", Source: wf}, &e); code != 500 || e.Error != "internal error" {
			t.Errorf("%s: %d %+v", fail, code, e)
		}
	}
	f := newFixture(t)
	f.srv.Store = failing{Store: store.NewMemory()}
	f.h = f.srv.Handler()
	if code := f.do(t, readTok, "GET /api/v1/runs", nil, &Error{}); code != 500 {
		t.Error(code)
	}
}

func TestQueueErrors(t *testing.T) {
	f := newFixture(t)
	_, _ = f.srv.Queue.Enqueue(sched.Item{ID: "run1"})
	if code := f.do(t, writeTok, "POST /api/v1/runs", SubmitRequest{Workflow: "ci", Source: wf}, &Error{}); code != 500 {
		t.Error("duplicate queue id:", code)
	}
	// A run whose queue item is gone still cancels.
	_ = f.srv.Store.CreateRun(context.Background(), store.Run{ID: "lost", State: store.Queued})
	if code := f.do(t, writeTok, "POST /api/v1/runs/lost/cancel", nil, &Error{}); code != 404 {
		t.Error("lost queue item:", code)
	}
}

func TestDefaults(t *testing.T) {
	s := &Server{}
	if a, b := s.newID(), s.newID(); len(a) != 32 || a == b {
		t.Fatal(a, b)
	}
	if time.Since(s.now()) > time.Minute {
		t.Fatal("now")
	}
}

func TestQueueItem(t *testing.T) {
	in := map[string]any{"env": "dev"}
	for conc, want := range map[string]string{
		"":               "{  false}",
		"concurrency: g": "{ g false}",
		"concurrency: {group: \"g-${{ inputs.env }}\", cancel-in-progress: true}":     "{ g-dev true}",
		"concurrency: {group: g, cancel-in-progress: \"${{ inputs.env == 'dev' }}\"}": "{ g true}",
		"concurrency: {group: g, cancel-in-progress: \"${{ fromJSON('x') }}\"}":       "error",
		"concurrency: \"${{ fromJSON('x') }}\"":                                       "error",
	} {
		w, ds := spec.Parse("w.yml", []byte("on: push\n"+conc+"\njobs: {a: {runs-on: x, steps: [{run: \"true\"}]}}\n"))
		if ds.HasErrors() {
			t.Fatalf("%q: %s", conc, ds)
		}
		it, err := queueItem(w, in)
		got := fmt.Sprintf("{%s %s %v}", it.ID, it.Group, it.CancelInProgress)
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("%q: %s, want %s", conc, got, want)
		}
	}
}
