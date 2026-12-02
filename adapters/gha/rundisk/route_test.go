package rundisk

import (
	"errors"
	"slices"
	"testing"
)

type fakeMgr struct {
	name  string
	calls *[]string
	disks []string
	err   error
}

func (f fakeMgr) Prepare(r string) error {
	*f.calls = append(*f.calls, f.name+" prepare "+r)
	return f.err
}
func (f fakeMgr) Release(r string) error {
	*f.calls = append(*f.calls, f.name+" release "+r)
	return f.err
}
func (f fakeMgr) Disks() ([]string, error) { return f.disks, f.err }

func TestByPrefix(t *testing.T) {
	var calls []string
	b := ByPrefix{"gha-": fakeMgr{name: "root", calls: &calls, disks: []string{"gha-1", "big-1"}},
		"big-": fakeMgr{name: "big", calls: &calls, disks: []string{"gha-1", "big-1"}}}
	_ = b.Prepare("gha-1")
	_ = b.Release("big-1")
	if !slices.Equal(calls, []string{"root prepare gha-1", "big release big-1"}) {
		t.Fatalf("calls %q", calls)
	}
	if d, err := b.Disks(); err != nil || !slices.Equal(d, []string{"big-1", "gha-1"}) {
		t.Fatalf("disks %v %v", d, err)
	}
	if b.Prepare("zzz") == nil || b.Release("zzz") == nil {
		t.Fatal("unknown runner")
	}
	b["e-"] = fakeMgr{calls: &calls, err: errors.New("x")}
	if _, err := b.Disks(); err == nil {
		t.Fatal("disks error")
	}
}
