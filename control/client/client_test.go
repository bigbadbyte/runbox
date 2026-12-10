package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

const wf = "on: workflow_dispatch\njobs:\n  a: {runs-on: x, steps: [{run: \"true\"}]}\n"

type clock struct{}

func (clock) Now() time.Time { return time.Now() }

func setup(t *testing.T) (*Client, *api.Server) {
	t.Helper()
	srv := &api.Server{Store: store.NewMemory(), Queue: sched.New(clock{}, time.Minute), StreamPoll: time.Millisecond,
		Auth: api.Tokens{api.HashToken("tok"): {Name: "me", Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}}}}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return &Client{Base: hs.URL + "/", Token: "tok", HTTP: hs.Client()}, srv
}

var bg = context.Background()

func TestCalls(t *testing.T) {
	c, _ := setup(t)
	run, err := c.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf})
	if err != nil || run.State != "queued" {
		t.Fatal(run, err)
	}
	if got, err := c.Run(bg, run.ID); err != nil || got.ID != run.ID {
		t.Fatal(got, err)
	}
	if runs, err := c.Runs(bg, "ci", "queued", 5); err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	if runs, _ := c.Runs(bg, "", "", 0); len(runs) != 1 {
		t.Fatal(runs)
	}
	cancelAndFollow(t, c, run.ID)
}

func cancelAndFollow(t *testing.T, c *Client, id string) {
	t.Helper()
	run := api.RunJSON{ID: id}
	if evs, err := c.Events(bg, run.ID, 0); err != nil || len(evs.Events) != 1 || evs.Next != 1 {
		t.Fatal(evs, err)
	}
	if got, err := c.Cancel(bg, run.ID); err != nil || got.State != "cancelled" {
		t.Fatal(got, err)
	}
	var seen []string
	last, err := c.Follow(bg, run.ID, 0, func(e api.EventJSON) { seen = append(seen, e.Type) })
	if err != nil || last != 2 || strings.Join(seen, ",") != "state,state" {
		t.Fatal(last, seen, err)
	}
}

// A finished run re-runs as a new run naming the old one.
func TestRerun(t *testing.T) {
	c, _ := setup(t)
	run, _ := c.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf})
	if _, err := c.Rerun(bg, run.ID, false); err == nil {
		t.Fatal("re-ran a queued run")
	}
	_, _ = c.Cancel(bg, run.ID)
	got, err := c.Rerun(bg, run.ID, true)
	if err != nil || got.RerunOf != run.ID || got.State != "queued" || got.ID == run.ID {
		t.Fatal(got, err)
	}
}

func TestErrors(t *testing.T) {
	c, _ := setup(t)
	_, err := c.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: "jobs: 1"})
	var e *Error
	if !errors.As(err, &e) || e.Status != 400 || !strings.Contains(e.Error(), "workflow has errors\n") {
		t.Fatal(err)
	}
	if _, err := c.Run(bg, "nope"); !errors.As(err, &e) || e.Status != 404 {
		t.Fatal(err)
	}
	if _, err := c.Follow(bg, "nope", 0, nil); !errors.As(err, &e) || e.Status != 404 {
		t.Fatal(err)
	}
}

func TestTransportErrors(t *testing.T) {
	c, _ := setup(t)
	var e *Error
	c.Token = "bad"
	if _, err := c.Runs(bg, "", "", 0); !errors.As(err, &e) || e.Status != 401 || e.Error() != "401: api: no valid token" {
		t.Fatal(err)
	}
	if _, err := (&Client{Base: "http://127.0.0.1:1"}).Run(bg, "x"); err == nil {
		t.Fatal("no server")
	}
	if _, err := (&Client{Base: "::"}).Run(bg, "x"); err == nil {
		t.Fatal("bad URL")
	}
	if _, err := c.Submit(bg, api.SubmitRequest{}); err == nil {
		t.Fatal("empty")
	}
}

// replies serves fixed replies.
func replies(t *testing.T, status int, body string) *Client {
	t.Helper()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(hs.Close)
	return &Client{Base: hs.URL}
}

func TestOddReplies(t *testing.T) {
	var e *Error
	if _, err := replies(t, 502, "<html>").Run(bg, "x"); !errors.As(err, &e) || e.Message != "Bad Gateway" {
		t.Fatal(err)
	}
	if _, err := replies(t, 200, "data: {x\n").Follow(bg, "x", 0, nil); err == nil || !strings.Contains(err.Error(), "stream") {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	n, err := replies(t, 200, "data: {\"seq\":4}\n").Follow(ctx, "x", 1, func(api.EventJSON) { cancel() })
	if n != 4 || !errors.Is(err, context.Canceled) {
		t.Fatal(n, err)
	}
	if _, err := (&Client{Base: "http://x"}).Submit(bg, api.SubmitRequest{Inputs: map[string]string{}}); err == nil {
		t.Fatal("no such host")
	}
}

func TestMarshalError(t *testing.T) {
	c := &Client{Base: "http://127.0.0.1:1"}
	if _, err := c.do(bg, "POST /x", func() {}); err == nil {
		t.Fatal("func marshalled")
	}
}
