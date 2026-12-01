package clonevol

import (
	"path/filepath"
	"testing"
)

func TestBtrfsCommandErrors(t *testing.T) {
	b := Btrfs{X: (&recExec{out: map[string]string{"btrfs subvolume show": showOut},
		fail: map[string]bool{"btrfs qgroup show": true}}).run}
	if _, err := b.Exclusive("/p/x"); err == nil {
		t.Fatal("qgroup show failure surfaces")
	}
	b = Btrfs{X: (&recExec{fail: map[string]bool{"btrfs filesystem du": true}}).run}
	if _, err := b.Total("/p/x"); err == nil {
		t.Fatal("du failure surfaces")
	}
	if err := (Btrfs{}).Check(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("statfs of a missing dir")
	}
}
