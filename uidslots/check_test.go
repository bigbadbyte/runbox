package uidslots

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSubids(t *testing.T, a *Allocator, uid, gid string) {
	t.Helper()
	for f, c := range map[string]string{"subuid": uid, "subgid": gid} {
		if err := os.WriteFile(filepath.Join(a.subidDir, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The host's real layout: bbb, sysbox, claude, gha-host-runners, and ours.
const hostSubids = "bbb:100000:65536\nsysbox:165536:65536\nclaude:231072:65536\ngha-host-runners:1879048192:4194304\n"

func TestCheck(t *testing.T) {
	a := newAlloc(t, DefaultBlock)
	ok := hostSubids + DefaultBlock.Line() + "\n"
	writeSubids(t, a, ok, ok)
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][2]string{
		"missing in subgid":  {ok, hostSubids},
		"overlap":            {ok + "x:1895825408:1\n", ok},
		"overlap from below": {ok + "y:1895800000:100000\n", ok},
	} {
		writeSubids(t, a, c[0], c[1])
		if err := a.Check(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	writeSubids(t, a, ok+"junk\nz:a:b\n", ok)
	if err := a.Check(); err != nil {
		t.Errorf("junk lines: %v", err)
	}
	low := newAlloc(t, Block{Owner: "o", Base: 1000, Size: 10, Slots: 1})
	if err := low.Check(); err == nil || !strings.Contains(err.Error(), "below") {
		t.Errorf("low base: %v", err)
	}
	b := newAlloc(t, DefaultBlock)
	if err := b.Check(); err == nil || !strings.Contains(err.Error(), DefaultBlock.Line()) {
		t.Errorf("no files: %v", err)
	}
}
