package scaler

import (
	"errors"
	"slices"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// recDisk is a rundisk.Manager that records calls (recManager's log).
type recDisk struct{ recManager }

func (d *recDisk) Disks() ([]string, error) { return d.slots, d.rec("disks", "disks") }

func diskFixture(t *testing.T, d *recDisk) *fixture {
	t.Helper()
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.Disk = d })
	f.sc.SetOnline(true)
	return f
}

// Disk before the sandbox, released when the runner is gone.
func TestDiskLifecycle(t *testing.T) {
	d := &recDisk{}
	f := diskFixture(t, d)
	f.event(ci.Event{Demand: 1})
	n := f.names()
	if len(n) != 1 || !slices.Equal(d.got(), []string{"prepare " + n[0]}) {
		t.Fatalf("%v %q", n, d.got())
	}
	d.fail = map[string]error{"release": errors.New("busy")} // logged only
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n[0]}}})
	if !slices.Equal(d.got(), []string{"prepare " + n[0], "release " + n[0]}) || len(f.names()) != 0 {
		t.Fatalf("%q %v", d.got(), f.names())
	}
}

// A failed disk revokes the registration and starts nothing; a failed
// create releases the disk.
func TestDiskStartFailures(t *testing.T) {
	d := &recDisk{}
	d.fail = map[string]error{"prepare": errors.New("no loop device")}
	f := diskFixture(t, d)
	f.event(ci.Event{Demand: 1})
	if len(f.names()) != 0 || len(f.pool.revokes()) != 1 {
		t.Fatalf("%v %v", f.names(), f.pool.revokes())
	}
	d.fail = nil
	f.backend.CreateErr = errors.New("no runtime")
	f.event(ci.Event{Demand: 1})
	got := d.got()
	if len(got) < 3 || got[len(got)-1] != "release "+got[len(got)-2][len("prepare "):] {
		t.Fatalf("disk of a failed create not released: %q", got)
	}
}

// Stale disks with this prefix and no runner go; others stay.
func TestCleanupStaleDisks(t *testing.T) {
	d := &recDisk{}
	f := diskFixture(t, d)
	f.event(ci.Event{Demand: 1})
	live := f.names()[0]
	d.slots = []string{live, "gha-acme-deadbeef", "other-12345678"}
	f.sc.CleanupStaleSlots()
	if got := d.got(); got[len(got)-1] != "release gha-acme-deadbeef" || slices.Contains(got, "release "+live) ||
		slices.Contains(got, "release other-12345678") {
		t.Fatalf("%q", got)
	}
	d.fail = map[string]error{"disks": errors.New("io")}
	before := len(d.got())
	f.sc.CleanupStaleSlots()
	if len(d.got()) != before+1 {
		t.Fatal("released after a failed listing")
	}
}
