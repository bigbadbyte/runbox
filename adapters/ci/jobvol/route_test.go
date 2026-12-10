package jobvol

import (
	"errors"
	"slices"
	"testing"
)

type fakeMgr struct {
	name  string
	calls *[]string
	slots []string
	err   error
}

func (f fakeMgr) Prepare(r string) error {
	*f.calls = append(*f.calls, f.name+" prepare "+r)
	return f.err
}
func (f fakeMgr) Attach(r, k string, _ []string, _ int) (string, error) {
	*f.calls = append(*f.calls, f.name+" attach "+r+" "+k)
	return "/d", f.err
}
func (f fakeMgr) Release(r string) error {
	*f.calls = append(*f.calls, f.name+" release "+r)
	return f.err
}
func (f fakeMgr) Slots() ([]string, error) { return f.slots, f.err }

func TestByPrefix(t *testing.T) {
	var calls []string
	b := ByPrefix{"gha-": fakeMgr{name: "root", calls: &calls, slots: []string{"gha-1", "x"}},
		"big-": fakeMgr{name: "big", calls: &calls, slots: []string{"big-1", "x"}}}
	_ = b.Prepare("gha-1")
	_, _ = b.Attach("big-1", KindRepo, nil, 2)
	_ = b.Release("big-1")
	if !slices.Equal(calls, []string{"root prepare gha-1", "big attach big-1 repo", "big release big-1"}) {
		t.Fatalf("calls %q", calls)
	}
	if s, err := b.Slots(); err != nil || !slices.Equal(s, []string{"big-1", "gha-1", "x"}) {
		t.Fatalf("slots %v %v", s, err)
	}
	if b.Prepare("zzz") == nil || b.Release("zzz") == nil {
		t.Fatal("unknown runner")
	}
	if _, err := b.Attach("zzz", KindRepo, nil, 2); err == nil {
		t.Fatal("unknown runner attach")
	}
	b["e-"] = fakeMgr{calls: &calls, err: errors.New("x")}
	if _, err := b.Slots(); err == nil {
		t.Fatal("slots error")
	}
}
