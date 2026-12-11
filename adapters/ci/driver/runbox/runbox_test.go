package runbox

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/ci/citest"
	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/client"
	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

const wf = "on: push\njobs:\n  build: {runs-on: linux, steps: [{run: \"true\"}]}\n"

type wall struct{}

func (wall) Now() time.Time { return time.Now() }

// server is a runbox control plane with a pool token "pool" and a user
// token "tok".
type server struct {
	api  *api.Server
	url  string
	user *client.Client
}

func newServer(t *testing.T) *server {
	t.Helper()
	rs := &api.MemRunners{}
	toks := api.Tokens{
		api.HashToken("tok"):  {Name: "me", Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}},
		api.HashToken("pool"): {Name: "host1", Scopes: []api.Scope{api.ScopePool}},
	}
	s := &api.Server{Store: store.NewMemory(), Queue: sched.New(wall{}, time.Minute), Auth: api.Chain{toks, rs}, Runners: rs}
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	return &server{api: s, url: hs.URL, user: &client.Client{Base: hs.URL, Token: "tok"}}
}

func (s *server) submit(t *testing.T) string {
	t.Helper()
	run, err := s.user.Submit(context.Background(), api.SubmitRequest{Workflow: "ci", Source: wf})
	if err != nil {
		t.Fatal(err)
	}
	return run.ID
}

func open(t *testing.T, s *server) *Pool {
	t.Helper()
	d, err := ci.Get(Name)
	if err != nil {
		t.Fatal(err)
	}
	p, err := d.Open(context.Background(), ci.PoolSpec{Name: "p", URL: s.url, Labels: []string{"linux"}, Credentials: ci.Credentials{Token: "pool"}})
	if err != nil {
		t.Fatal(err)
	}
	pool := p.(*Pool)
	pool.Poll = time.Millisecond
	return pool
}

func TestContract(t *testing.T) {
	citest.Run(t, func(t *testing.T) citest.Harness {
		s := newServer(t)
		return citest.Harness{Pool: open(t, s), Driver: Name, AddJob: func(t *testing.T) { s.submit(t) }}
	})
}

func TestOpen(t *testing.T) {
	s := newServer(t)
	d, _ := ci.Get(Name)
	if im := d.Image(); im.Contract != Contract || len(im.Init) == 0 || im.Init[0] != "/usr/local/bin/runbox" {
		t.Fatal(d.Image())
	}
	for _, spec := range []ci.PoolSpec{{URL: s.url}, {URL: s.url, Credentials: ci.Credentials{Token: "bad"}}} {
		if _, err := d.Open(context.Background(), spec); err == nil {
			t.Fatal("opened with", spec.Credentials)
		}
	}
}

// events records the pool's events until stop says so.
type events struct {
	mu   sync.Mutex
	all  []ci.Event
	stop func([]ci.Event) bool
	done context.CancelFunc
	err  error
}

func (e *events) HandleEvent(_ context.Context, ev ci.Event) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all = append(e.all, ev)
	if e.stop(e.all) {
		e.done()
	}
	return e.err
}

// A runner the pool registered runs a run with only its env; the pool
// reports it Started and Completed, then revokes it.
func TestRunnerLifecycle(t *testing.T) {
	s := newServer(t)
	p := open(t, s)
	id := s.submit(t)
	ctx := context.Background()
	reg, err := p.Register(ctx, "r1")
	if err != nil || reg.Env[EnvName] != "r1" || reg.Env[EnvServer] != s.url || !strings.HasPrefix(reg.Env[EnvToken], api.RunnerTokenPrefix) {
		t.Fatal(reg, err)
	}
	runRemotely(t, &client.Client{Base: reg.Env[EnvServer], Token: reg.Env[EnvToken]}, "r1", store.Failed)
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rec := &events{done: cancel, stop: func(all []ci.Event) bool { return len(all[len(all)-1].Completed) > 0 }}
	if err := p.Run(rctx, rec); err != nil {
		t.Fatal(err)
	}
	last := rec.all[len(rec.all)-1]
	want := ci.RunnerJob{Runner: "r1", Result: "failure", Job: ci.Job{ID: id, Name: "ci", RunID: id}}
	if len(last.Started) != 1 || last.Started[0].Runner != "r1" || last.Completed[0] != want || last.Demand != 0 {
		t.Fatalf("%+v", last)
	}
	if st, _ := p.status(ctx); len(st.Runners) != 0 {
		t.Fatal("not revoked:", st.Runners)
	}
}

// A pool whose runners are smaller than a run needs sees no demand for it,
// and its runner can't lease it; a big enough pool can.
func TestCapacity(t *testing.T) {
	s := newServer(t)
	big := "on: push\njobs:\n  build: {runs-on: linux, resources: {memoryMB: 8192}, steps: [{run: \"true\"}]}\n"
	if _, err := s.user.Submit(context.Background(), api.SubmitRequest{Workflow: "big", Source: big}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// In this order: after the 8192 runner leases the run, the pool's demand counts it.
	for _, c := range []struct {
		mem  int64
		want int
	}{{4096, 0}, {8192, 1}} {
		mem, want := c.mem, c.want
		d, _ := ci.Get(Name)
		p, err := d.Open(ctx, ci.PoolSpec{Name: "p", URL: s.url, Labels: []string{"linux"}, Credentials: ci.Credentials{Token: "pool"},
			Capacity: ci.Capacity{MemoryMB: mem}})
		if err != nil {
			t.Fatal(err)
		}
		pool := p.(*Pool)
		st, _ := pool.status(ctx)
		name := fmt.Sprint("r", mem)
		reg, _ := pool.Register(ctx, name)
		_, ok, err := (&client.Client{Base: s.url, Token: reg.Env[EnvToken]}).Lease(ctx, sched.Offer{Worker: name})
		if st.Demand != want || ok != (want == 1) || err != nil {
			t.Fatal(mem, st.Demand, ok, err)
		}
	}
}

// runRemotely leases, starts and ends a run as runner name would.
func runRemotely(t *testing.T, c *client.Client, name string, end store.State) {
	t.Helper()
	ctx := context.Background()
	l, ok, err := c.Lease(ctx, sched.Offer{Worker: name})
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := c.Start(ctx, l); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(ctx, l, ledger.End{State: end}); err != nil {
		t.Fatal(err)
	}
	if err := c.Complete(ctx, l); err != nil {
		t.Fatal(err)
	}
}

// A runner still running is Started once, not Completed; demand counts it.
func TestRunStartedOnce(t *testing.T) {
	s := newServer(t)
	p := open(t, s)
	s.submit(t)
	reg, _ := p.Register(context.Background(), "r1")
	c := &client.Client{Base: s.url, Token: reg.Env[EnvToken]}
	l, _, _ := c.Lease(context.Background(), sched.Offer{Worker: "r1"})
	if _, err := c.Start(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rec := &events{done: cancel, stop: func(all []ci.Event) bool { return len(all) == 3 }}
	if err := p.Run(ctx, rec); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range rec.all {
		n += len(ev.Started)
		if len(ev.Completed) != 0 || ev.Demand != 1 {
			t.Fatalf("%+v", ev)
		}
	}
	if n != 1 {
		t.Fatal("started", n, "times")
	}
}

func TestRunErrors(t *testing.T) {
	s := newServer(t)
	p := open(t, s)
	boom := errors.New("boom")
	rec := &events{done: func() {}, stop: func([]ci.Event) bool { return false }, err: boom}
	if err := p.Run(context.Background(), rec); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	p.client.Token = "revoked"
	rec.err = nil
	if err := p.Run(context.Background(), rec); !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatal(err)
	}
	if err := p.Delete(context.Background()); err == nil {
		t.Fatal("Delete with a bad token")
	}
	if _, err := p.Register(context.Background(), "x"); err == nil {
		t.Fatal("Register with a bad token")
	}
}

func TestResult(t *testing.T) {
	for in, want := range map[string]string{"succeeded": "success", "failed": "failure", "cancelled": "cancelled", "timed-out": "timed_out"} {
		if got := result(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

type settings map[string]string

func (s settings) Get(k string) string { return s[k] }
func (s settings) Set(k, v string)     { s[k] = v }

func TestConfig(t *testing.T) {
	d, _ := ci.Get(Name)
	c := d.(ci.Configurable)
	if len(c.Config().Options) != 1 || c.Finalize(settings{}, nil) != nil {
		t.Fatal(c.Config())
	}
	if errs := c.Validate(settings{}); len(errs) != 1 {
		t.Fatal(errs)
	}
	s := settings{keyToken: "t"}
	if errs := c.Validate(s); errs != nil || c.Credentials(s).Token != "t" {
		t.Fatal(errs)
	}
}
