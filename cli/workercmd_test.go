package cli

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/client"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

// A host's `runbox worker` runs a run submitted to a server it reaches
// only through the API (a workers:run token), with the local runner.
func TestWorkerCmd(t *testing.T) {
	srv := &api.Server{Store: store.NewMemory(), Queue: sched.New(wallClock{}, time.Minute), StreamPoll: time.Millisecond,
		Auth: api.Tokens{api.HashToken("tok"): {Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}},
			api.HashToken("work"): {Scopes: []api.Scope{api.ScopeWork}}}}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	user := &client.Client{Base: hs.URL, Token: "tok"}
	bigSrc := strings.Replace(good, "runs-on:", "resources: {memoryMB: 8192}\n    runs-on:", 1)
	big, err := user.Submit(context.Background(), api.SubmitRequest{Workflow: "big", Source: bigSrc, Priority: 9})
	if err != nil {
		t.Fatal(err)
	}
	run, err := user.Submit(context.Background(), api.SubmitRequest{Workflow: "ci", Source: good})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan result, 1)
	cmd := workerCmd{remote: remote{getenv: func(k string) string {
		return map[string]string{EnvServer: hs.URL, EnvToken: "work"}[k]
	}}, hostname: func() (string, error) { return "host1", nil }}
	go func() {
		var out, errb syncBuf
		args := []string{"-runner", "local", "-workdir", t.TempDir(), "-workers", "2", "-memory-mb", "1024", "-native=false"}
		code := cmd.Run(ctx, args, IO{Stdout: &out, Stderr: &errb})
		done <- result{code, out.String(), errb.String()}
	}()
	var state string
	if _, err := user.Follow(context.Background(), run.ID, 0, func(api.EventJSON) {}); err == nil {
		r, _ := user.Run(context.Background(), run.ID)
		state = r.State
	}
	cancel()
	r := <-done
	if r.code != ExitOK || state != "succeeded" || !strings.Contains(r.stderr, "2 workers serving "+hs.URL) {
		t.Fatal(r, state)
	}
	if b, _ := user.Run(context.Background(), big.ID); b.State != "queued" || b.Needs == nil || b.Needs.MemoryMB != 8192 {
		t.Fatalf("a run too big for the workers: %+v", b)
	}
}

func TestWorkerCmdErrors(t *testing.T) {
	env := map[string]string{EnvToken: "work", EnvServer: "http://127.0.0.1:1"}
	cmd := workerCmd{remote: remote{getenv: func(k string) string { return env[k] }},
		hostname: func() (string, error) { return "", errors.New("no hostname") }}
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{}, ExitUsage, ""},
		{[]string{"-runner", "local", "x"}, ExitUsage, ""},
		{[]string{"-runner", "local", "-workers", "0"}, ExitUsage, ""},
		{[]string{"-runner", "local", "-run-timeout", "-1s"}, ExitUsage, ""},
		{[]string{"-runner", "local", "-memory-mb", "-1"}, ExitUsage, ""},
		{[]string{"-bogus"}, ExitUsage, ""},
		{[]string{"-runner", "local"}, ExitFail, "no hostname"},
		{[]string{"-runner", "nope", "-name", "h"}, ExitFail, "-runner"},
		{[]string{"-runner", "local", "-token-file", "/nonexistent"}, ExitFail, "nonexistent"},
	} {
		var errb strings.Builder
		code := cmd.Run(context.Background(), c.args, IO{Stdout: io.Discard, Stderr: &errb})
		if code != c.code || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%v: %d %s", c.args, code, errb.String())
		}
	}
	// An unreachable server: the workers report it and keep trying until stopped.
	ctx, cancel := context.WithCancel(context.Background())
	errb := &syncBuf{}
	go func() {
		for !strings.Contains(errb.String(), "lease") {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	if code := (workerCmd{remote: cmd.remote}).Run(ctx, []string{"-runner", "local", "-name", "h"}, IO{Stdout: io.Discard, Stderr: errb}); code != ExitOK {
		t.Fatal(code, errb.String())
	}
}

// A pool's runner: `runbox worker -once` with its registration token and
// name runs one run and exits; a second start is refused.
func TestWorkerCmdOnce(t *testing.T) {
	oncePoll = time.Millisecond
	rs := &api.MemRunners{}
	toks := api.Tokens{api.HashToken("tok"): {Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}},
		api.HashToken("pool"): {Name: "daemon", Scopes: []api.Scope{api.ScopePool}}}
	srv := &api.Server{Store: store.NewMemory(), Queue: sched.New(wallClock{}, time.Minute), Auth: api.Chain{toks, rs}, Runners: rs}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	pool := &client.Client{Base: hs.URL, Token: "pool"}
	reg, err := pool.Register(context.Background(), sched.Offer{Worker: "r1", Labels: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{EnvServer: hs.URL, EnvToken: reg.Token, EnvName: "r1"}
	cmd := workerCmd{remote: remote{getenv: func(k string) string { return env[k] }}}
	done := make(chan result, 1)
	go func() {
		var errb syncBuf
		code := cmd.Run(context.Background(), []string{"-once", "-runner", "local", "-workdir", t.TempDir()}, IO{Stdout: io.Discard, Stderr: &errb})
		done <- result{code, "", errb.String()}
	}()
	time.Sleep(20 * time.Millisecond) // it waits for a run
	user := &client.Client{Base: hs.URL, Token: "tok"}
	run, err := user.Submit(context.Background(), api.SubmitRequest{Workflow: "ci", Source: good})
	if err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.code != ExitOK || !strings.Contains(r.stderr, "r1 waiting for one run") {
		t.Fatal(r)
	}
	if got, _ := user.Run(context.Background(), run.ID); got.State != "succeeded" {
		t.Fatal(got.State)
	}
	var errb strings.Builder
	if code := cmd.Run(context.Background(), []string{"-once", "-runner", "local"}, IO{Stdout: io.Discard, Stderr: &errb}); code != ExitFail ||
		!strings.Contains(errb.String(), "403") {
		t.Fatal("a used runner token leased again:", code, errb.String())
	}
}

func TestWorkerCmdOnceStops(t *testing.T) {
	oncePoll = time.Millisecond
	env := map[string]string{EnvToken: "work", EnvServer: "http://127.0.0.1:1"}
	cmd := workerCmd{remote: remote{getenv: func(k string) string { return env[k] }}}
	for _, args := range [][]string{{"-once", "-runner", "local"}, {"-once", "-name", "a", "-workers", "2", "-runner", "local"},
		{"-label", "", "-runner", "local"}} {
		if code := cmd.Run(context.Background(), args, IO{Stdout: io.Discard, Stderr: io.Discard}); code != ExitUsage {
			t.Fatal(args, code)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	errb := &syncBuf{}
	go func() {
		for !strings.Contains(errb.String(), "lease") {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	args := []string{"-once", "-name", "r", "-label", "x", "-label", "y", "-runner", "local"}
	if code := cmd.Run(ctx, args, IO{Stdout: io.Discard, Stderr: errb}); code != ExitOK {
		t.Fatal(code, errb.String())
	}
}

// -run-timeout stops a run that takes longer; it ends timed-out.
func TestWorkerCmdRunTimeout(t *testing.T) {
	oncePoll = time.Millisecond
	srv := &api.Server{Store: store.NewMemory(), Queue: sched.New(wallClock{}, time.Minute),
		Auth: api.Tokens{api.HashToken("tok"): {Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite, api.ScopeWork}}}}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	user := &client.Client{Base: hs.URL, Token: "tok"}
	slow := "on: workflow_dispatch\njobs:\n  slow: {runs-on: x, steps: [{run: sleep 30}]}\n"
	run, err := user.Submit(context.Background(), api.SubmitRequest{Workflow: "ci", Source: slow})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{EnvServer: hs.URL, EnvToken: "tok"}
	cmd := workerCmd{remote: remote{getenv: func(k string) string { return env[k] }}}
	var errb syncBuf
	start := time.Now()
	args := []string{"-once", "-name", "w", "-runner", "local", "-workdir", t.TempDir(), "-run-timeout", "300ms"}
	if code := cmd.Run(context.Background(), args, IO{Stdout: io.Discard, Stderr: &errb}); code != ExitOK || time.Since(start) > 20*time.Second {
		t.Fatal(code, time.Since(start), errb.String())
	}
	if got, _ := user.Run(context.Background(), run.ID); got.State != string(store.TimedOut) {
		t.Fatal(got.State)
	}
}
