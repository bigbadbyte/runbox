package privhelper

import (
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/resources"
)

var (
	resPol = Policy{NamePrefix: []string{"gha-"}, Sandboxes: []string{"sandbox-gha."}}
	cid    = strings.Repeat("ab", 32)
	other  = strings.Repeat("cd", 32)
)

type fakeRes struct{ many bool }

func (f fakeRes) Name(id string) string {
	if id == cid {
		return "sandbox-gha." + runner
	}
	return "postgres"
}

func (f fakeRes) DiskUsage(string) map[string]int64 { return map[string]int64{"/": 7} }

func (f fakeRes) Nested(string) ([]resources.Nested, error) {
	n := 1
	if f.many {
		n = maxNested + 5
	}
	return make([]resources.Nested, n), nil
}

func resCaller(f fakeRes) Caller {
	return callerFunc(func(r Request) (Response, error) {
		b, _ := Encode(r)
		resp := Handle(b, resPol, Doers{Res: f})
		if resp.Err != "" {
			return resp, errors.New(resp.Err)
		}
		return resp, nil
	})
}

// Runner containers are read; others, bad ids and a policy without
// sandboxes are refused.
func TestRes(t *testing.T) {
	c := ResClient{C: resCaller(fakeRes{})}
	if u := c.DiskUsage(cid); u["/"] != 7 {
		t.Fatalf("disk %v", u)
	}
	if ns, err := c.Nested(cid); err != nil || len(ns) != 1 {
		t.Fatalf("nested %v %v", ns, err)
	}
	if u := c.DiskUsage(other); u != nil {
		t.Fatalf("not a runner: %v", u)
	}
	if _, err := c.Nested("abc"); err == nil || !strings.Contains(err.Error(), "not a container id") {
		t.Fatalf("bad id: %v", err)
	}
	if ns, _ := (ResClient{C: resCaller(fakeRes{many: true})}).Nested(cid); len(ns) != maxNested {
		t.Fatalf("capped: %d", len(ns))
	}
	for _, r := range []Request{{Op: "res.x", Container: cid}} {
		if err := resPol.Validate(r); err == nil {
			t.Errorf("%+v: want refusal", r)
		}
	}
	if err := (Policy{NamePrefix: []string{"gha-"}}).Validate(Request{Op: OpResDisk, Container: cid}); err == nil {
		t.Error("res op without sandboxes accepted")
	}
	if err := (Policy{Sandboxes: []string{""}}).ours("x"); err == nil {
		t.Error("empty prefix matched")
	}
}
