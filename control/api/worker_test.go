package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
)

const workTok = "work-token"

func workFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.srv.Auth.(Tokens)[HashToken(workTok)] = Principal{Name: "host1", Scopes: []Scope{ScopeWork}}
	return f
}

func (f *fixture) leaseRun(t *testing.T) LeaseJSON {
	t.Helper()
	var reply LeaseReply
	if code := f.do(t, workTok, "POST /api/v1/worker/lease", LeaseRequest{Worker: "w1", Labels: []string{"x"}}, &reply); code != 200 ||
		reply.Lease == nil {
		t.Fatal(code, reply)
	}
	return *reply.Lease
}

// A remote worker's whole run, through the worker endpoints.
func TestWorkerFlow(t *testing.T) {
	f := workFixture(t)
	var reply LeaseReply
	if code := f.do(t, workTok, "POST /api/v1/worker/lease", LeaseRequest{Worker: "w1"}, &reply); code != 200 || reply.Lease != nil {
		t.Fatal("empty queue:", code, reply)
	}
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	l := f.leaseRun(t)
	if l.ID != "run1" || l.Attempt != 1 || l.Worker != "w1" || !l.Expires.Equal(f.clock.Add(time.Minute)) {
		t.Fatalf("%+v", l)
	}
	var work WorkJSON
	if code := f.do(t, workTok, "POST /api/v1/worker/start", l, &work); code != 200 || work.Run.State != "running" || work.Source != wf {
		t.Fatal(code, work)
	}
	recs := RecordRequest{Lease: l, Events: []RecordJSON{{Job: "build", Type: "step-start", Data: []byte(`{"step":1}`)},
		{Job: "build", Type: "log", Data: []byte(`{"text":"hi"}`)}}}
	if code := f.do(t, workTok, "POST /api/v1/worker/events", recs, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	finishRemote(t, f, l)
}

// finishRemote heartbeats, finishes and completes run1's lease, then checks
// the run.
func finishRemote(t *testing.T, f *fixture, l LeaseJSON) {
	t.Helper()
	f.clock = f.clock.Add(30 * time.Second)
	var next LeaseJSON
	if code := f.do(t, workTok, "POST /api/v1/worker/heartbeat", l, &next); code != 200 || !next.Expires.Equal(f.clock.Add(time.Minute)) {
		t.Fatal(code, next)
	}
	var st StateJSON
	if code := f.do(t, workTok, "POST /api/v1/worker/state", next, &st); code != 200 || st.State != "running" {
		t.Fatal(code, st)
	}
	fin := FinishRequest{Lease: next, State: "succeeded", Jobs: map[string]string{"build": "succeeded", "test": "skipped"}}
	if code := f.do(t, workTok, "POST /api/v1/worker/finish", fin, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	if code := f.do(t, workTok, "POST /api/v1/worker/complete", next, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	var run RunJSON
	f.do(t, readTok, "GET /api/v1/runs/run1", nil, &run)
	if run.State != "succeeded" || run.Jobs[0].State != "succeeded" || run.Jobs[1].State != "skipped" || run.Jobs[0].Done != 0 {
		t.Fatalf("%+v", run)
	}
	var evs EventList
	if f.do(t, readTok, "GET /api/v1/runs/run1/events", nil, &evs); len(evs.Events) != 5 {
		t.Fatalf("%+v", evs)
	}
}

// An old lease can change nothing: 409 with code "stale".
func TestWorkerStale(t *testing.T) {
	f := workFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	l := f.leaseRun(t)
	old := l
	old.Attempt = 0
	for _, call := range []string{"heartbeat", "complete", "start"} {
		var e Error
		if code := f.do(t, workTok, "POST /api/v1/worker/"+call, old, &e); code != http.StatusConflict || e.Code != "stale" {
			t.Errorf("%s: %d %+v", call, code, e)
		}
	}
	for call, body := range map[string]any{"events": RecordRequest{Lease: old}, "finish": FinishRequest{Lease: old, State: "failed"}} {
		var e Error
		if code := f.do(t, workTok, "POST /api/v1/worker/"+call, body, &e); code != http.StatusConflict || e.Code != "stale" {
			t.Errorf("%s: %d %+v", call, code, e)
		}
	}
	var e Error
	if code := f.do(t, workTok, "POST /api/v1/worker/state", LeaseJSON{ID: "nope"}, &e); code != 404 || e.Code != "not-found" {
		t.Error(code, e)
	}
}

func TestWorkerBadRequests(t *testing.T) {
	f := workFixture(t)
	for _, c := range []struct {
		call string
		body any
	}{
		{"lease", LeaseRequest{}},
		{"lease", "{"},
		{"heartbeat", "{"},
		{"events", "{"},
		{"finish", "{"},
	} {
		var e Error
		if code := f.do(t, workTok, "POST /api/v1/worker/"+c.call, c.body, &e); code != 400 {
			t.Errorf("%s %v: %d %+v", c.call, c.body, code, e)
		}
	}
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	l := f.leaseRun(t)
	_, _ = f.srv.Store.UpdateRun(t.Context(), "run1", func(r *store.Run) error { r.State = store.Running; return nil })
	var e Error
	if code := f.do(t, workTok, "POST /api/v1/worker/finish", FinishRequest{Lease: l, State: "running"}, &e); code != 409 || e.Code != "transition" {
		t.Error(code, e)
	}
}

// A runs:write token can't act as a worker, nor a worker token submit.
func TestWorkerScope(t *testing.T) {
	f := workFixture(t)
	if code := f.do(t, writeTok, "POST /api/v1/worker/lease", LeaseRequest{Worker: "w"}, &Error{}); code != http.StatusForbidden {
		t.Error(code)
	}
	if code := f.do(t, workTok, "POST /api/v1/runs", SubmitRequest{Workflow: "ci", Source: wf}, &Error{}); code != http.StatusForbidden {
		t.Error(code)
	}
}
