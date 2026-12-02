package privhelper

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
)

var clonePol = Policy{NamePrefix: []string{"gha-"}, Clones: []string{"data"}}

func TestValidateClones(t *testing.T) {
	ok := []Request{
		{Op: OpClones, Volume: "data"},
		{Op: OpCloneOpen, Volume: "data"},
		{Op: OpCloneStats, Volume: "data"},
		{Op: OpClonePrepare, Volume: "data", Runner: runner},
		{Op: OpCloneRelease, Volume: "data", Runner: runner},
		{Op: OpClonePromote, Volume: "data", Runner: runner},
	}
	for _, r := range ok {
		if err := clonePol.Validate(r); err != nil {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	bad := []Request{
		{Op: OpClones, Volume: "other"},
		{Op: OpCloneOpen},
		{Op: OpClonePrepare, Volume: "other", Runner: runner},
		{Op: OpClonePrepare, Volume: "data", Runner: "../x"},
		{Op: OpClonePromote, Volume: "data", Runner: "other-0123abcd"},
	}
	for _, r := range bad {
		if err := clonePol.Validate(r); err == nil {
			t.Fatalf("accepted %+v", r)
		}
	}
	for _, op := range []Op{OpClones, OpCloneOpen, OpClonePrepare, OpCloneRelease, OpClonePromote} {
		if err := pol.Validate(Request{Op: op, Volume: "data", Runner: runner}); err == nil || !strings.Contains(err.Error(), "no cloned volume") {
			t.Fatalf("%s without clones: %v", op, err)
		}
	}
}

// fakeClones records calls; err fails every one.
type fakeClones struct {
	calls []string
	err   error
}

func (f *fakeClones) rec(s string) error { f.calls = append(f.calls, s); return f.err }

func (f *fakeClones) Prepare(v, r string) (float64, error) {
	return 0.5, f.rec("prepare " + v + " " + r)
}
func (f *fakeClones) Release(v, r string) error { return f.rec("release " + v + " " + r) }
func (f *fakeClones) Promote(v, r string) (clonemgr.Promotion, error) {
	if err := f.rec("promote " + v + " " + r); err != nil {
		return clonemgr.Promotion{}, err
	}
	return clonemgr.Promotion{Result: "skipped", Reason: "too_large"}, nil
}
func (f *fakeClones) Stats(v string) (clonemgr.Stats, error) {
	st := clonemgr.Stats{Layers: []clonemgr.Layer{{Name: "pool", Size: 10, Free: 5}}}
	st.ActiveBytes = 7
	return st, f.rec("stats " + v)
}
func (f *fakeClones) Runners(v string) ([]string, error) {
	return []string{runner}, f.rec("runners " + v)
}
func (f *fakeClones) Open(v string) (bool, string, error) { return false, "space", f.rec("open " + v) }

// callerFunc answers calls by handling them directly.
type callerFunc func(Request) (Response, error)

func (c callerFunc) Call(r Request) (Response, error) { return c(r) }

func direct(m Doers) Caller {
	return callerFunc(func(r Request) (Response, error) {
		b, _ := Encode(r)
		resp := Handle(b, clonePol, m)
		if resp.Err != "" {
			return resp, errors.New(resp.Err)
		}
		return resp, nil
	})
}

func TestCloneClient(t *testing.T) {
	m := &fakeClones{}
	c := CloneClient{C: direct(Doers{Clones: m})}
	if secs, err := c.Prepare("data", runner); err != nil || secs != 0.5 {
		t.Fatal(secs, err)
	}
	if res, err := c.Promote("data", runner); err != nil || res != (clonemgr.Promotion{Result: "skipped", Reason: "too_large"}) {
		t.Fatalf("promote: %+v %v", res, err)
	}
	if st, err := c.Stats("data"); err != nil || st.ActiveBytes != 7 || len(st.Layers) != 1 || st.Layers[0].Free != 5 {
		t.Fatalf("stats: %+v %v", st, err)
	}
	if names, err := c.Runners("data"); err != nil || !slices.Equal(names, []string{runner}) {
		t.Fatalf("runners: %v %v", names, err)
	}
	if open, why, err := c.Open("data"); err != nil || open || why != "space" {
		t.Fatalf("open: %v %q %v", open, why, err)
	}
	if err := c.Release("data", runner); err != nil {
		t.Fatal(err)
	}
	want := []string{"prepare data " + runner, "promote data " + runner, "stats data", "runners data", "open data", "release data " + runner}
	if !slices.Equal(m.calls, want) {
		t.Fatalf("calls = %q", m.calls)
	}
	m.err = errors.New("boom")
	if res, err := c.Promote("data", runner); err == nil || res.Result != "failed" {
		t.Fatalf("failed promote: %+v %v", res, err)
	}
	if secs, err := c.Prepare("other", runner); err == nil || secs >= 0 || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("refusal: %v", err)
	}
	if _, err := c.Stats("other"); err == nil {
		t.Fatal("stats of an unknown volume")
	}
}
