package client

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/api/tokentest"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

// An admin sees pools and workers, revokes a runner, and issues and
// revokes tokens.
func TestAdmin(t *testing.T) {
	rs, ts := &api.MemRunners{}, &tokentest.Memory{}
	adminTok, _ := ts.Issue(bg, "root", []api.Scope{api.ScopeAdmin, api.ScopeWrite, api.ScopePool, api.ScopeWork})
	srv := &api.Server{Store: store.NewMemory(), Queue: sched.New(clock{}, time.Minute), Auth: api.Chain{ts, rs}, Runners: rs, Tokens: ts}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	admin := &Client{Base: hs.URL, Token: adminTok}
	reg, _ := admin.Register(bg, sched.Offer{Worker: "r1"})
	if p, err := admin.Pools(bg); err != nil || len(p) != 1 || p[0].Name != "root" || p[0].Runners[0].ID != reg.ID {
		t.Fatal(p, err)
	}
	if err := admin.RevokeRunner(bg, "root", reg.ID); err != nil {
		t.Fatal(err)
	}
	if p, _ := admin.Pools(bg); len(p) != 0 {
		t.Fatal(p)
	}
	_, _ = admin.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf})
	_, _, _ = admin.Lease(bg, sched.Offer{Worker: "w1", Labels: []string{"x"}})
	if w, err := admin.Workers(bg); err != nil || len(w) != 1 || w[0].Worker != "w1" || w[0].Workflow != "ci" {
		t.Fatal(w, err)
	}
	checkTokens(t, admin)
}

func checkTokens(t *testing.T, admin *Client) {
	t.Helper()
	tok, err := admin.IssueToken(bg, "ci", []api.Scope{api.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.IssueToken(bg, "ci", []api.Scope{api.ScopeRead}); !errors.Is(err, api.ErrTokenExists) {
		t.Fatal(err)
	}
	ci := &Client{Base: admin.Base, Token: tok}
	if _, err := ci.Runs(bg, "", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.Tokens(bg); !errors.Is(err, api.ErrForbidden) {
		t.Fatal(err)
	}
	if l, err := admin.Tokens(bg); err != nil || len(l) != 2 {
		t.Fatal(l, err)
	}
	if err := admin.RevokeToken(bg, "ci"); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.Runs(bg, "", "", 0); !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatal(err)
	}
}
