package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/sched"
)

const poolTok = "pool-token"

// poolFixture has a pool token and runner registrations.
func poolFixture(t *testing.T) *fixture {
	t.Helper()
	f := workFixture(t)
	toks := f.srv.Auth.(Tokens)
	toks[HashToken(poolTok)] = Principal{Name: "daemon", Scopes: []Scope{ScopePool}}
	rs := &MemRunners{}
	f.srv.Runners, f.srv.Auth = rs, Chain{toks, rs}
	f.h = f.srv.Handler()
	return f
}

func (f *fixture) register(t *testing.T, name string, labels ...string) Registration {
	t.Helper()
	var reg Registration
	if code := f.do(t, poolTok, "POST /api/v1/pool/runners", RegisterRequest{Name: name, Labels: labels}, &reg); code != 201 ||
		!strings.HasPrefix(reg.Token, RunnerTokenPrefix) || reg.ID == "" {
		t.Fatal(code, reg)
	}
	return reg
}

func (f *fixture) status(t *testing.T, query string) PoolStatus {
	t.Helper()
	var st PoolStatus
	if code := f.do(t, poolTok, "GET /api/v1/pool/status"+query, nil, &st); code != 200 {
		t.Fatal(code)
	}
	return st
}

// A runner leases one run as itself, with its registered labels, and may
// act on that run only.
func TestPoolRunnerFlow(t *testing.T) {
	f := poolFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	if st := f.status(t, "?labels=x"); st.Demand != 1 || len(st.Runners) != 0 {
		t.Fatalf("%+v", st)
	}
	if st := f.status(t, "?labels=y"); st.Demand != 0 {
		t.Fatalf("%+v", st)
	}
	f.register(t, "wrong", "y")
	reg := f.register(t, "r1", "x")
	l := leaseOnce(t, f, reg.Token)
	var work WorkJSON
	if code := f.do(t, reg.Token, "POST /api/v1/worker/start", l, &work); code != 200 || work.Run.State != "running" {
		t.Fatal(code, work)
	}
	st := f.status(t, "")
	r1 := PoolRunner{ID: st.Runners[0].ID, Name: "r1", Run: "run1", Workflow: "ci", State: "running"}
	if len(st.Runners) != 2 || st.Runners[0] != r1 || st.Runners[1].Run != "" || st.Demand != 1 {
		t.Fatalf("%+v", st)
	}
	finishAs(t, f, reg.Token, l)
}

// leaseOnce: a runner leases (with its own labels, whatever it asks for)
// only as itself, and only once.
func leaseOnce(t *testing.T, f *fixture, tok string) LeaseJSON {
	t.Helper()
	var reply LeaseReply
	if code := f.do(t, tok, "POST /api/v1/worker/lease", LeaseRequest{Worker: "other", Labels: []string{"*"}}, &reply); code != 403 {
		t.Fatal("leased as another worker:", code)
	}
	if code := f.do(t, tok, "POST /api/v1/worker/lease", LeaseRequest{Worker: "r1", Labels: []string{"*"}}, &reply); code != 200 ||
		reply.Lease == nil || reply.Lease.ID != "run1" || reply.Lease.Worker != "r1" {
		t.Fatal(code, reply)
	}
	l := *reply.Lease
	if code := f.do(t, tok, "POST /api/v1/worker/lease", LeaseRequest{Worker: "r1"}, &reply); code != 403 {
		t.Fatal("second lease:", code)
	}
	return l
}

// finishAs checks a runner can't touch others' leases, then finishes its own.
func finishAs(t *testing.T, f *fixture, tok string, l LeaseJSON) {
	t.Helper()
	other := l
	other.Worker = "w1"
	for _, path := range []string{"heartbeat", "complete", "start", "state"} {
		if code := f.do(t, tok, "POST /api/v1/worker/"+path, other, &Ack{}); code != 403 {
			t.Fatal(path, code)
		}
	}
	if code := f.do(t, tok, "POST /api/v1/worker/events", RecordRequest{Lease: other}, &Ack{}); code != 403 {
		t.Fatal(code)
	}
	if code := f.do(t, tok, "POST /api/v1/worker/finish", FinishRequest{Lease: other, State: "succeeded"}, &Ack{}); code != 403 {
		t.Fatal(code)
	}
	if code := f.do(t, tok, "POST /api/v1/worker/finish", FinishRequest{Lease: l, State: "succeeded"}, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	if code := f.do(t, tok, "POST /api/v1/worker/complete", l, &Ack{}); code != 200 {
		t.Fatal(code)
	}
}

func TestPoolRegisterAndRevoke(t *testing.T) {
	f := poolFixture(t)
	reg := f.register(t, "r1") // no labels: any
	var e Error
	if code := f.do(t, poolTok, "POST /api/v1/pool/runners", RegisterRequest{Name: "r1"}, &e); code != 409 || e.Code != "runner-exists" {
		t.Fatal(code, e)
	}
	if code := f.do(t, poolTok, "POST /api/v1/pool/runners", RegisterRequest{Name: "a b"}, &e); code != 400 {
		t.Fatal(code, e)
	}
	if code := f.do(t, poolTok, "POST /api/v1/pool/runners", "{", &e); code != 400 {
		t.Fatal(code, e)
	}
	if code := f.do(t, workTok, "POST /api/v1/pool/runners", RegisterRequest{Name: "r2"}, &e); code != 403 {
		t.Fatal("a worker token registered a runner:", code)
	}
	if code := f.do(t, reg.Token, "GET /api/v1/pool/status", nil, &e); code != 403 {
		t.Fatal("a runner token read pool status:", code)
	}
	if code := f.do(t, reg.Token, "GET /api/v1/runs", nil, &e); code != 403 {
		t.Fatal("a runner token read runs:", code)
	}
	if code := f.do(t, poolTok, "DELETE /api/v1/pool/runners/"+reg.ID, nil, &Ack{}); code != 200 {
		t.Fatal(code)
	}
	if code := f.do(t, reg.Token, "POST /api/v1/worker/lease", LeaseRequest{Worker: "r1"}, &e); code != 401 {
		t.Fatal("revoked token still works:", code)
	}
	if st := f.status(t, ""); len(st.Runners) != 0 {
		t.Fatalf("%+v", st)
	}
	if code := f.do(t, poolTok, "DELETE /api/v1/pool/runners/nope", nil, &Ack{}); code != 200 {
		t.Fatal(code)
	}
}

func TestPoolWithoutRunners(t *testing.T) {
	f := workFixture(t)
	f.srv.Auth.(Tokens)[HashToken(poolTok)] = Principal{Name: "daemon", Scopes: []Scope{ScopePool}}
	for _, call := range []string{"POST /api/v1/pool/runners", "DELETE /api/v1/pool/runners/x", "GET /api/v1/pool/status"} {
		var e Error
		if code := f.do(t, poolTok, call, RegisterRequest{Name: "r"}, &e); code != 404 || e.Code != "no-pools" {
			t.Fatal(call, code, e)
		}
	}
}

// A status whose runner's run vanished from the store is a server error.
func TestPoolStatusStoreError(t *testing.T) {
	f := poolFixture(t)
	rs := f.srv.Runners.(*MemRunners)
	f.register(t, "r1")
	rs.byName["r1"].Run = "gone"
	if code := f.do(t, poolTok, "GET /api/v1/pool/status", nil, &Error{}); code != 404 {
		t.Fatal(code)
	}
}

func TestMemRunnersPerPool(t *testing.T) {
	rs := &MemRunners{}
	a, _ := rs.Register("p1", sched.Offer{Worker: "r1"})
	if _, err := rs.Register("p2", sched.Offer{Worker: "r1"}); err != ErrRunnerExists {
		t.Fatal(err)
	}
	_ = rs.Revoke("p2", a.ID) // not p2's
	if got := rs.List("p1"); len(got) != 1 || len(rs.List("p2")) != 0 {
		t.Fatal(got)
	}
	if ok, err := rs.Bind("nobody", func() (string, bool) { return "", true }); ok || err != ErrForbidden {
		t.Fatal(ok, err)
	}
	if ok, err := rs.Bind("r1", func() (string, bool) { return "", false }); ok || err != nil {
		t.Fatal("an empty lease uses up the runner:", ok, err)
	}
	if ok, err := rs.Bind("r1", func() (string, bool) { return "run1", true }); !ok || err != nil {
		t.Fatal(ok, err)
	}
	checkRunnerAuth(t, rs, a.Token)
}

func checkRunnerAuth(t *testing.T, rs *MemRunners, tok string) {
	t.Helper()
	req := httptest.NewRequest("GET", "/", nil)
	if _, err := rs.Authenticate(req); err != ErrUnauthenticated {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if p, err := rs.Authenticate(req); err != nil || !p.Runner || p.Name != "r1" || !p.Has(ScopeWork) {
		t.Fatal(p, err)
	}
	if _, err := (Chain{}).Authenticate(req); err != ErrUnauthenticated {
		t.Fatal(err)
	}
}
