package client

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
	if st, err := pool.PoolStatus(bg, sched.Offer{Labels: []string{"x"}}); err != nil || st.Demand != 1 {
		t.Fatal(st, err)
	}
	reg, err := pool.Register(bg, sched.Offer{Worker: "r1", Labels: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Register(bg, sched.Offer{Worker: "r1"}); !errors.Is(err, api.ErrRunnerExists) {
		t.Fatal(err)
	}
	runOnly(t, &Client{Base: hs.URL, Token: reg.Token})
	st, err := pool.PoolStatus(bg, sched.Offer{})
	if err != nil || st.Demand != 0 || len(st.Runners) != 1 || st.Runners[0].State != "succeeded" {
		t.Fatalf("%+v %v", st, err)
	}
	if err := pool.Revoke(bg, reg.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (&Client{Base: hs.URL, Token: reg.Token}).Lease(bg, sched.Offer{Worker: "r1"}); !errors.Is(err, api.ErrUnauthenticated) {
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

// Capacity goes along: PoolStatus as a query, Register and Lease in the body.
func TestCapacity(t *testing.T) {
	var got []string
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.URL.RawQuery+string(b))
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(hs.Close)
	c := &Client{Base: hs.URL, Token: "t"}
	o := sched.Offer{Worker: "r", Labels: []string{"x", "y"}, Capacity: sched.Resources{CPUs: 1.5, MemoryMB: 512}}
	_, err := c.PoolStatus(bg, o)
	_, regErr := c.Register(bg, o)
	_, _, leaseErr := c.Lease(bg, o)
	if err := errors.Join(err, regErr, leaseErr); err != nil {
		t.Fatal(err)
	}
	capJSON := `"capacity":{"cpus":1.5,"memoryMB":512}`
	if len(got) != 3 || got[0] != "cpus=1.5&labels=x%2Cy&memoryMB=512" || !strings.Contains(got[1], capJSON) || !strings.Contains(got[2], capJSON) {
		t.Fatal(got)
	}
}
