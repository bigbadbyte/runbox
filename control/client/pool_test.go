package client

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/worker"
)

// A pool registers a runner; the runner, holding only its own token, runs
// one queued run, and the pool sees demand and the run's state.
func TestPoolRunner(t *testing.T) {
	rs := &api.MemRunners{}
	toks := api.Tokens{
		api.HashToken("tok"):  {Name: "me", Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}},
		api.HashToken("pool"): {Name: "daemon", Scopes: []api.Scope{api.ScopePool}},
	}
	srv := &api.Server{Store: store.NewMemory(), Queue: sched.New(clock{}, time.Minute), Auth: api.Chain{toks, rs}, Runners: rs}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	user, pool := &Client{Base: hs.URL, Token: "tok"}, &Client{Base: hs.URL, Token: "pool"}
	if _, err := user.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf}); err != nil {
		t.Fatal(err)
	}
	if st, err := pool.PoolStatus(bg, []string{"x"}); err != nil || st.Demand != 1 {
		t.Fatal(st, err)
	}
	reg, err := pool.Register(bg, "r1", []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Register(bg, "r1", nil); !errors.Is(err, api.ErrRunnerExists) {
		t.Fatal(err)
	}
	runOnly(t, &Client{Base: hs.URL, Token: reg.Token})
	st, err := pool.PoolStatus(bg, nil)
	if err != nil || st.Demand != 0 || len(st.Runners) != 1 || st.Runners[0].State != "succeeded" {
		t.Fatalf("%+v %v", st, err)
	}
	if err := pool.Revoke(bg, reg.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (&Client{Base: hs.URL, Token: reg.Token}).Lease(bg, "r1", nil); !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatal(err)
	}
}

// runOnly: runner r1 runs the queued run, then may lease no other.
func runOnly(t *testing.T, runner *Client) {
	t.Helper()
	w := &worker.Worker{Name: "r1", Labels: []string{"ignored"}, Queue: runner, Ledger: runner, Runner: stepRunner,
		Dir: t.TempDir(), Heartbeat: time.Millisecond}
	if ran, err := w.Once(bg); !ran || err != nil {
		t.Fatal(ran, err)
	}
	if _, err := w.Once(bg); !errors.Is(err, api.ErrForbidden) {
		t.Fatal("a runner leased twice:", err)
	}
}
