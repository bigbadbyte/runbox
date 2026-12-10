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
		code := cmd.Run(ctx, []string{"-runner", "local", "-workdir", t.TempDir(), "-workers", "2"}, IO{Stdout: &out, Stderr: &errb})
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
