package cli

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"strings"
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

const withInput = "on: {workflow_dispatch: {inputs: {x: {type: number}}}}\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo\n"

const failing = "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: exit 3\n"

// apiFixture is an API server with one in-process worker whose fake runner
// logs each step's command and fails "exit 3".
type apiFixture struct {
	srv *api.Server
	url string
	env map[string]string
	fs  map[string]string
}

func newAPI(t *testing.T, withWorker bool) *apiFixture {
	t.Helper()
	st, q := store.NewMemory(), sched.New(wallClock{}, time.Minute)
	srv := &api.Server{Store: st, Queue: q, StreamPoll: time.Millisecond, Workflows: st,
		Auth: api.Tokens{api.HashToken("tok"): {Name: "me", Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}}}}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	if withWorker {
		ctx, cancel := context.WithCancel(context.Background())
		loc := ledger.Local{Store: st, Queue: q}
		w := &worker.Worker{Name: "w", Labels: []string{sched.AnyLabel}, Queue: loc, Ledger: loc, Dir: t.TempDir(), Poll: time.Millisecond, Runner: fakeRunner}
		done := make(chan struct{})
		go func() { w.Serve(ctx, nil); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
	}
	return &apiFixture{srv: srv, url: hs.URL, env: map[string]string{EnvServer: hs.URL, EnvToken: "tok"},
		fs: map[string]string{"ci.yml": withInput, "bad.yml": failing, "tokfile": " tok\n"}}
}

func fakeRunner(j worker.Job) (exec.Runner, error) {
	return exec.RunnerFunc(func(_ context.Context, in exec.Instance) exec.Outcome {
		res := exec.Success
		for i, s := range in.Job.Steps {
			j.Events(in.Name, agent.Event{Type: agent.EvStepStart, Step: i + 1, Name: "step"})
			j.Events(in.Name, agent.Event{Type: agent.EvLog, Step: i + 1, Text: "ran " + s.Run.Value})
			j.Events(in.Name, agent.Event{Type: agent.EvStepEnd, Step: i + 1, Conclusion: "success"})
			if s.Run.Value == "exit 3" {
				res = exec.Failure
			}
		}
		return exec.Outcome{Result: res}
	}), nil
}

func (f *apiFixture) remote() remote {
	return remote{getenv: func(k string) string { return f.env[k] }, readFile: func(name string) ([]byte, error) {
		s, ok := f.fs[name]
		if !ok {
			return nil, errors.New("no file " + name)
		}
		return []byte(s), nil
	}}
}

func (f *apiFixture) root() Command {
	r := f.remote()
	return NewGroup("runbox", "test").Add(submitCmd{r}).Add(runsCmd{r}).Add(logsCmd{r}).Add(cancelCmd(r)).Add(rerunCmd{r}).
		Add(approveCmd(r)).Add(rejectCmd(r))
}

func TestSubmitFollow(t *testing.T) {
	f := newAPI(t, true)
	r := run(t, f.root(), "", "submit", "-f", "-input", "x=1", "ci.yml")
	if r.code != ExitOK || !strings.Contains(r.stdout, "a | ran echo") || !strings.Contains(r.stdout, "== run succeeded") {
		t.Fatal(r)
	}
	checkViews(t, f, strings.SplitN(r.stdout, "\n", 2)[0])
	r = run(t, f.root(), "", "submit", "-f", "-name", "other", "bad.yml")
	if r.code != ExitFail || !strings.Contains(r.stdout, "== run failed") {
		t.Fatal(r)
	}
}

// checkViews reads a finished run back with logs and runs.
func checkViews(t *testing.T, f *apiFixture, id string) {
	t.Helper()
	if r := run(t, f.root(), "", "logs", id); r.code != ExitOK || !strings.Contains(r.stdout, "a > step") ||
		!strings.Contains(r.stdout, "a < step 1: success") {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "logs", "-json", "-f", id); r.code != ExitOK || !strings.HasPrefix(r.stdout, `{"seq":1,`) {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "runs", id); r.code != ExitOK || !strings.Contains(r.stdout, id+"  ci  succeeded") ||
		!strings.Contains(r.stdout, "1/1") {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "runs", "-json", "-workflow", "ci"); r.code != ExitOK || !strings.Contains(r.stdout, `"id": "`+id) {
		t.Fatal(r)
	}
}

func TestSubmitCancel(t *testing.T) {
	f := newAPI(t, false) // no worker: the run stays queued
	r := run(t, f.root(), "", "submit", "-server", f.url, "-token-file", "tokfile", "-job", "a", "-priority", "3", "ci.yml")
	id := strings.TrimSpace(r.stdout)
	if r.code != ExitOK || len(id) != 32 {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "runs", "-state", "queued"); !strings.Contains(r.stdout, id+"  ci  queued") {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "cancel", id); r.code != ExitOK || !strings.Contains(r.stdout, "cancelled") {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "logs", "-f", id); r.code != ExitFail || !strings.Contains(r.stdout, "== run cancelled") {
		t.Fatal(r)
	}
}

// A failed run re-runs: the new run is queued and names the old one.
func TestRerunCmd(t *testing.T) {
	f := newAPI(t, true)
	r := run(t, f.root(), "", "submit", "-f", "bad.yml")
	id := strings.TrimSpace(strings.SplitN(r.stdout, "\n", 2)[0])
	if r.code != ExitFail || id == "" {
		t.Fatal(r)
	}
	r = run(t, f.root(), "", "rerun", "-failed", id)
	if r.code != ExitOK || !strings.Contains(r.stdout, "  bad  queued") || strings.HasPrefix(r.stdout, id) {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "rerun", "-json", id); r.code != ExitOK || !strings.Contains(r.stdout, `"rerunOf": "`+id) {
		t.Fatal(r)
	}
}

func TestRemoteUsage(t *testing.T) {
	f := newAPI(t, false)
	for _, args := range [][]string{{"submit"}, {"submit", "-bogus"}, {"logs"}, {"logs", "-bogus"}, {"runs", "a", "b"},
		{"runs", "-bogus"}, {"cancel"}, {"cancel", "-bogus"}, {"approve"}, {"reject", "-bogus"}, {"rerun"}, {"rerun", "-bogus"},
		{"submit", "-registered", "-name", "x", "ci"}} {
		if r := run(t, f.root(), "", args...); r.code != ExitUsage {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := run(t, f.root(), "", "submit", "-h"); r.code != ExitOK || !strings.Contains(r.stderr, EnvToken) {
		t.Fatal(r)
	}
}

func TestRemoteErrors(t *testing.T) {
	f := newAPI(t, false)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"submit", "nope.yml"}, "no file nope.yml"},
		{[]string{"submit", "-input", "x", "ci.yml"}, "-input"},
		{[]string{"submit", "-token-file", "nope", "ci.yml"}, "no file nope"},
		{[]string{"logs", "zz"}, "404"},
		{[]string{"logs", "-f", "zz"}, "404"},
		{[]string{"runs", "zz"}, "404"},
		{[]string{"cancel", "zz"}, "404"},
		{[]string{"approve", "zz"}, "404"},
		{[]string{"rerun", "zz"}, "404"},
	} {
		if r := run(t, f.root(), "", c.args...); r.code != ExitFail || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%v: %+v", c.args, r)
		}
	}
}

// Without a token nothing is sent; the commands say how to give one.
func TestNoToken(t *testing.T) {
	f := newAPI(t, false)
	delete(f.env, EnvToken)
	for _, cmd := range []string{"submit ci.yml", "logs x", "runs", "cancel x", "rerun x"} {
		r := run(t, f.root(), "", strings.Fields(cmd)...)
		if r.code != ExitFail || !strings.Contains(r.stderr, "no API token") {
			t.Errorf("%s: %+v", cmd, r)
		}
	}
	delete(f.env, EnvServer)
	f.env[EnvToken] = "tok"
	cl, err := f.remote().client(&remoteFlags{})
	if err != nil || cl.Base != defaultServer {
		t.Fatal(cl, err)
	}
}

func TestPrintEvent(t *testing.T) {
	var b bytes.Buffer
	for _, e := range []api.EventJSON{
		{Type: "hello"},
		{Type: "state", Job: "a", Data: []byte(`{"state":"failed","error":"boom"}`)},
		{Type: "log", Job: "a", Data: []byte(`not json`)},
		{Type: "step-start", Job: "a", Data: []byte(`{"name":"s","jobAttempt":2}`)},
		{Type: "step-end", Job: "a", Data: []byte(`{"step":1,"conclusion":"failure","attempt":3}`)},
	} {
		printEvent(&b, e, false)
	}
	if b.String() != "== a failed: boom\na | \na#2 > s\na < step 1: failure (attempt 3)\n" {
		t.Fatalf("%q", b.String())
	}
	if (remote{}).withDefaults().getenv == nil || exitOf("cancelled") != ExitFail {
		t.Fatal("defaults")
	}
}
