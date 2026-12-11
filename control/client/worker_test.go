package client

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/worker"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
)

// remote is an API server, a client with runs:write and one with
// workers:run.
func remote(t *testing.T) (user, work *Client, srv *api.Server) {
	t.Helper()
	srv = &api.Server{Store: store.NewMemory(), Queue: sched.New(clock{}, time.Minute), StreamPoll: time.Millisecond,
		Auth: api.Tokens{
			api.HashToken("tok"):  {Name: "me", Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}},
			api.HashToken("work"): {Name: "host", Scopes: []api.Scope{api.ScopeWork}},
		}}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return &Client{Base: hs.URL, Token: "tok"}, &Client{Base: hs.URL, Token: "work"}, srv
}

func stepRunner(j worker.Job) (exec.Runner, error) {
	return exec.RunnerFunc(func(_ context.Context, in exec.Instance) exec.Outcome {
		j.Events(in.Name, agent.Event{Type: agent.EvStepStart, Step: 1, Name: "s"})
		j.Events(in.Name, agent.Event{Type: agent.EvLog, Step: 1, Text: "remote " + string(j.Run.Source[:3])})
		j.Events(in.Name, agent.Event{Type: agent.EvStepEnd, Step: 1, Conclusion: "success"})
		return exec.Outcome{Result: exec.Success}
	}), nil
}

// A worker that reaches the control plane only through the API runs a
// submitted run to its end; the user follows it live.
func TestRemoteWorker(t *testing.T) {
	user, work, _ := remote(t)
	run, err := user.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf})
	if err != nil {
		t.Fatal(err)
	}
	w := &worker.Worker{Name: "remote-1", Labels: []string{"x"}, Queue: work, Ledger: work, Runner: stepRunner, Dir: t.TempDir(), Heartbeat: time.Millisecond}
	if ran, err := w.Once(bg); !ran || err != nil {
		t.Fatal(ran, err)
	}
	var logs []string
	if _, err := user.Follow(bg, run.ID, 0, func(e api.EventJSON) { logs = append(logs, e.Type) }); err != nil {
		t.Fatal(err)
	}
	got, _ := user.Run(bg, run.ID)
	if got.State != "succeeded" || got.Jobs[0].State != "succeeded" || got.Jobs[0].Done != 1 || len(logs) != 6 || logs[3] != "log" {
		t.Fatalf("%+v %v", got, logs)
	}
	if ran, err := w.Once(bg); ran || err != nil {
		t.Fatal("empty queue:", ran, err)
	}
}

// Cancelling through the API stops a remote worker's run.
func TestRemoteCancel(t *testing.T) {
	user, work, _ := remote(t)
	run, _ := user.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf})
	started := make(chan struct{})
	runner := func(worker.Job) (exec.Runner, error) {
		return exec.RunnerFunc(func(ctx context.Context, _ exec.Instance) exec.Outcome {
			close(started)
			<-ctx.Done()
			return exec.Outcome{Result: exec.Cancelled}
		}), nil
	}
	w := &worker.Worker{Name: "remote-1", Labels: []string{"x"}, Queue: work, Ledger: work, Runner: runner, Dir: t.TempDir(), Heartbeat: time.Millisecond}
	go func() { <-started; _, _ = user.Cancel(bg, run.ID) }()
	if _, err := w.Once(bg); err != nil {
		t.Fatal(err)
	}
	if got, _ := user.Run(bg, run.ID); got.State != "cancelled" {
		t.Fatal(got.State)
	}
}

// API errors come back as the queue's and store's own errors.
func TestWorkerCallErrors(t *testing.T) {
	user, work, srv := remote(t)
	_, _ = user.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf})
	l, ok, err := work.Lease(bg, sched.Offer{Worker: "w", Labels: []string{sched.AnyLabel}})
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if l2, err := work.Heartbeat(bg, l); err != nil || l2.Attempt != l.Attempt {
		t.Fatal(l2, err)
	}
	stale := l
	stale.Attempt = 9
	if _, err := work.Heartbeat(bg, stale); !errors.Is(err, sched.ErrStale) {
		t.Fatal(err)
	}
	if _, err := work.Start(bg, stale); !errors.Is(err, sched.ErrStale) {
		t.Fatal(err)
	}
	_, _ = srv.Store.UpdateRun(bg, l.ID, func(r *store.Run) error { r.State = store.Cancelled; return nil })
	if _, err := work.Start(bg, l); !errors.Is(err, store.ErrTransition) {
		t.Fatal(err)
	}
	if err := work.Complete(bg, l); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := user.Lease(bg, sched.Offer{Worker: "w"}); ok || !errors.Is(err, api.ErrForbidden) {
		t.Fatal(err)
	}
	if (&Error{Code: "unknown"}).Unwrap() != nil {
		t.Fatal("unknown code")
	}
}

func TestRunOf(t *testing.T) {
	fin := time.Unix(9, 0)
	r := runOf(api.WorkJSON{Run: api.RunJSON{ID: "r", State: "running", Finished: &fin, Jobs: []api.JobJSON{{Name: "a", Steps: 2}},
		Event: "push", Untrusted: true}, Source: "x", Payload: []byte(`{"ref":"r"}`)})
	if r.ID != "r" || !r.Finished.Equal(fin) || string(r.Source) != "x" || r.Jobs[0].Steps != 2 || r.Event != "push" || !r.Untrusted ||
		string(r.Payload) != `{"ref":"r"}` {
		t.Fatalf("%+v", r)
	}
	// Record and Finish carry what they're given.
	_, work, _ := remote(t)
	l := sched.Lease{ID: "none"}
	if err := work.Record(bg, l, ledger.Record{Type: "log"}); !errors.Is(err, sched.ErrNotFound) {
		t.Fatal(err)
	}
	if err := work.Finish(bg, l, ledger.End{State: store.Failed, Jobs: map[string]store.State{"a": store.Failed}}); !errors.Is(err, sched.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := work.State(bg, l); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}
