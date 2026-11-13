package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/resources"
	"testing"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime/host/sandbox"
)

func TestSubuidEnd(t *testing.T) {
	// No subuid entries: start above the 0-65535 user range.
	dir := t.TempDir()
	for _, f := range []string{"subuid", "subgid"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := subuidEndFrom(dir); got != 65536 {
		t.Fatalf("no entries: got %d, want 65536", got)
	}
	// Entries: round up to a 65536 boundary.
	if err := os.WriteFile(filepath.Join(dir, "subuid"), []byte("sysbox:165536:65536\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := subuidEndFrom(dir); got != 262144 {
		t.Fatalf("sysbox 165536:65536: got %d, want 262144", got)
	}
	// The highest entry wins.
	if err := os.WriteFile(filepath.Join(dir, "subgid"), []byte("bbb:100000:65536\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := subuidEndFrom(dir); got != 262144 {
		t.Fatalf("highest entry: got %d, want 262144", got)
	}
}

func TestSlotOf(t *testing.T) {
	// slotOf is relative to subuidEnd (the host's first free id after
	// /etc/subuid). With no subuid entries that's 65536.
	dir := t.TempDir()
	for _, f := range []string{"subuid", "subgid"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Temporarily point subuidEnd at the empty dir.
	old := subuidDir
	subuidDir = dir
	defer func() { subuidDir = old }()
	if got := slotOf(65536); got != 0 {
		t.Fatalf("slotOf(65536): got %d, want 0", got)
	}
	if got := slotOf(65536 + 3*65536); got != 3 {
		t.Fatalf("slotOf(65536+3*65536): got %d, want 3", got)
	}
}

func TestRangeFor(t *testing.T) {
	dir := t.TempDir()
	runners := filepath.Join(dir, "runners")
	if err := os.MkdirAll(runners, 0o755); err != nil {
		t.Fatal(err)
	}
	old := Dir
	Dir = dir
	defer func() { Dir = old }()

	u := Userns{Enabled: true, Base: 300000, Slots: 2}

	// First runner gets slot 0.
	r, err := u.RangeFor("r1")
	if err != nil || r.UIDBase != 300000 {
		t.Fatalf("r1: %+v %v", r, err)
	}
	// Mark slot 0 as used.
	if err := os.MkdirAll(filepath.Join(runners, "r1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runners, "r1", "userns-slot"), []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Second runner gets slot 1.
	r, err = u.RangeFor("r2")
	if err != nil || r.UIDBase != 365536 {
		t.Fatalf("r2: %+v %v", r, err)
	}
	// r1 keeps its range (daemon restart).
	r, err = u.RangeFor("r1")
	if err != nil || r.UIDBase != 300000 {
		t.Fatalf("r1 again: %+v %v", r, err)
	}
	// No free slots.
	if err := os.MkdirAll(filepath.Join(runners, "r2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runners, "r2", "userns-slot"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = u.RangeFor("r3"); err == nil {
		t.Fatal("r3: expected no free range")
	}
}

func TestRanges(t *testing.T) {
	u := Userns{Enabled: true, Base: 300000, Slots: 3}
	rs := u.ranges()
	if len(rs) != 3 || rs[0].UIDBase != 300000 || rs[1].UIDBase != 365536 || rs[2].UIDBase != 431072 {
		t.Fatalf("ranges: %+v", rs)
	}
	for _, r := range rs {
		if r.UIDSize != 65536 {
			t.Fatalf("size: %+v", r)
		}
	}
}

func TestNetFields(t *testing.T) {
	e := newEngine()
	st := start{eng: e, s: spec("r1")}
	st.h.ID = "abc123"
	n := netFields(context.Background(), st)
	if n == nil || n.If != "eth0" || n.IP != "10.213.0.9" || n.PrefixLen != 24 || n.GW != "10.213.0.1" {
		t.Fatalf("netFields %+v", n)
	}
}

func TestResolvConf(t *testing.T) {
	if got := string(resolvConf([]string{"10.213.0.1", "1.1.1.1"})); got != "nameserver 10.213.0.1\nnameserver 1.1.1.1\n" {
		t.Fatalf("resolvConf %q", got)
	}
	// empty: the host's non-loopback nameservers (this host has some).
	got := resolvConf(nil)
	if len(got) == 0 {
		t.Skip("host has no non-loopback nameservers")
	}
	if strings.Contains(string(got), "127.") {
		t.Fatalf("hostResolvConf has loopback: %q", got)
	}
}

func TestUsernsPrepare(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chown needs root")
	}
	dir := t.TempDir()
	old := Dir
	Dir = dir
	defer func() { Dir = old }()
	ly := layout{filepath.Join(dir, "runners", "r1")}
	if err := prepareDirs(ly); err != nil {
		t.Fatal(err)
	}
	p := Prepare{Spec: sandbox.Spec{Userns: &sandbox.UsernsSpec{UIDBase: 327680, UIDSize: 65536}, ResolvConf: "nameserver 10.213.0.1\n"}}
	if err := usernsPrepare(ly, &p); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{ly.upper(), ly.work(), ly.docker()} {
		var st os.FileInfo
		var err error
		if st, err = os.Stat(d); err != nil {
			t.Fatal(err)
		}
		if st.Sys().(*syscall.Stat_t).Uid != 327680 {
			t.Fatalf("%s uid %d, want 327680", d, st.Sys().(*syscall.Stat_t).Uid)
		}
	}
	b, err := os.ReadFile(filepath.Join(ly.dir, "userns-slot"))
	if err != nil || strings.TrimSpace(string(b)) != "4" {
		t.Fatalf("userns-slot %q %v", b, err)
	}
}

func TestStartUserns(t *testing.T) {
	b, _, sys := setup(t)
	b.SetUserns(Userns{Enabled: true, Base: 327680, Slots: 2})
	ctx := context.Background()
	h, err := b.Start(ctx, spec("r1"))
	if err != nil {
		t.Fatal(err)
	}
	unit := resources.HostUnit(h.ID)
	u, ok := sys.units[unit]
	if !ok || u.Slice != "gha-runners-p.slice" {
		t.Fatalf("unit %+v", u)
	}
	var sp sandbox.Spec
	raw, _ := os.ReadFile(filepath.Join(runnerDir("r1"), "sandbox.json"))
	if err := json.Unmarshal(raw, &sp); err != nil {
		t.Fatal(err)
	}
	if sp.Userns == nil || sp.Userns.UIDBase != 327680 {
		t.Fatalf("userns %+v", sp.Userns)
	}
	if sp.Net == nil || sp.Net.If != "eth0" || sp.Net.IP != "10.213.0.9" || sp.Net.PrefixLen != 24 || sp.Net.GW != "10.213.0.1" {
		t.Fatalf("net %+v", sp.Net)
	}
	// the child writes resolv.conf into the overlay it mounts (the parent
	// can't); the spec carries it.
	if !strings.Contains(sp.ResolvConf, "nameserver") {
		t.Fatalf("spec resolv.conf %q", sp.ResolvConf)
	}
	if err := b.Remove(ctx, h, "p/ci"); err != nil {
		t.Fatal(err)
	}
}

func TestCapabilitiesUserns(t *testing.T) {
	e, s := newEngine(), newSys()
	b := New(func() (Engine, Images, error) { return e, e, nil }, s, &Local{Sys: s, Self: "/x"})
	if got := b.Capabilities().Isolation; got != "process" {
		t.Fatalf("without userns: %q", got)
	}
	b.SetUserns(Userns{Enabled: true})
	if got := b.Capabilities().Isolation; got != "container+userns" {
		t.Fatalf("with userns: %q", got)
	}
}
