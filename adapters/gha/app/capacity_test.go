package app

import (
	"errors"
	"io"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/hub"
)

func fakeMeminfo(t *testing.T, body string, err error) {
	t.Helper()
	old := Meminfo
	Meminfo = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), err }
	t.Cleanup(func() { Meminfo = old })
}

func fakeDisk(t *testing.T, free map[string]int64) {
	t.Helper()
	old := FreeDiskMB
	FreeDiskMB = func(d string) (int64, bool) { n, ok := free[d]; return n, ok }
	t.Cleanup(func() { FreeDiskMB = old })
}

func TestHostCapacity(t *testing.T) {
	fakeDisk(t, map[string]int64{"/": 5000})
	fakeMeminfo(t, "MemTotal:       65536000 kB\nMemAvailable:   1048576 kB\n", nil)
	c := HostCapacity(config.HostConfig{Reserve: config.HostResources{CPUs: 1, MemoryMB: 1000}})
	if c.CPUs != float64(goruntime.NumCPU())-1 || c.MemoryMB != 64000-1000 {
		t.Fatalf("detected minus reserve: %+v", c)
	}
	c = HostCapacity(config.HostConfig{Capacity: config.HostResources{CPUs: 2, MemoryMB: 100}, Reserve: config.HostResources{CPUs: 4, MemoryMB: 50}})
	if c != (hub.Capacity{CPUs: 0, MemoryMB: 50, DiskMB: 5000}) {
		t.Fatalf("configured, reserve over capacity clamps to 0: %+v", c)
	}
	fakeDisk(t, map[string]int64{"/var/lib/docker": 9000, "/": 5000})
	c = HostCapacity(config.HostConfig{Reserve: config.HostResources{DiskMB: 1000}})
	if c.DiskMB != 8000 {
		t.Fatalf("first existing disk dir minus reserve: %+v", c)
	}
	c = HostCapacity(config.HostConfig{Capacity: config.HostResources{DiskMB: 300}, Reserve: config.HostResources{DiskMB: 1000}})
	if c.DiskMB != 0 {
		t.Fatalf("configured disk, reserve over it: %+v", c)
	}
	if n, ok := MemAvailableMB(); !ok || n != 1024 {
		t.Fatalf("MemAvailable %d %v", n, ok)
	}
	fakeMeminfo(t, "", errors.New("no proc"))
	if _, ok := MemAvailableMB(); ok {
		t.Fatal("unreadable meminfo")
	}
	fakeMeminfo(t, "MemAvailable: lots kB\n", nil)
	if _, ok := MemAvailableMB(); ok {
		t.Fatal("bad number")
	}
}

func admCfg(t *testing.T, extra string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte("url: https://github.com/acme\ntoken: t\nmaxRunners: 10\n" + extra))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRealFreeDisk(t *testing.T) {
	if _, ok := FreeDiskMB(t.TempDir()); !ok {
		t.Fatal("temp dir")
	}
	if _, ok := FreeDiskMB("/nonexistent/x"); ok {
		t.Fatal("missing dir")
	}
}

func TestNewAdmissionDisk(t *testing.T) {
	fakeDisk(t, map[string]int64{"/": 50000})
	_, err := NewAdmission(admCfg(t, "runner: {resources: {max: {diskMB: 80000}, min: {diskMB: 60000}}}\n"))
	if err == nil || !strings.Contains(err.Error(), "in disk") || !strings.Contains(err.Error(), "diskMB=60000") {
		t.Fatalf("min disk over the host: %v", err)
	}
	a, err := NewAdmission(admCfg(t, "runner: {resources: {max: {diskMB: 20000}, min: {diskMB: 20000}}}\n"))
	if err != nil || a.Ledger.DiskMB != 50000 || a.Need.DiskMB != 20000 {
		t.Fatalf("%+v %v", a, err)
	}
	if n := a.FreeSlots(10); n != 2 {
		t.Fatalf("50 GB / 20 GB: 2, got %d", n)
	}
	if ref := a.Admit(hub.Request{Key: "a"}); ref != nil {
		t.Fatal(ref)
	}
	if n := a.FreeSlots(10); n != 1 {
		t.Fatalf("one booked: 1, got %d", n)
	}
	a.Force("b", hub.Capacity{})
	if ref := a.Admit(hub.Request{Key: "c"}); ref == nil || !strings.Contains(ref.Reason, "disk") {
		t.Fatalf("disk refusal: %v", ref)
	}
}

func TestNewAdmission(t *testing.T) {
	if a, err := NewAdmission(admCfg(t, "")); a != nil || err != nil {
		t.Fatalf("no min: no admission, got %v %v", a, err)
	}
	if _, err := NewAdmission(admCfg(t, "runner: {resources: {min: {cpus: 4}}}\nhost: {capacity: {cpus: 2}}\n")); err == nil ||
		!strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("min over the host: %v", err)
	}
	a, err := NewAdmission(admCfg(t, "runner: {resources: {min: {cpus: 2}}}\nhost: {capacity: {cpus: 8, memoryMB: 1000}}\n"))
	if err != nil || a.Ledger.CPUs != 8 || a.Need.CPUs != 2 || a.MemAvail == nil {
		t.Fatalf("%+v %v", a, err)
	}
}

// The ledger books the min, not the limit; FreeSlots counts the mins that
// still fit, and MemAvailable caps memory.
func TestAdmissionBooksMinAndCountsSlots(t *testing.T) {
	avail, known := int64(1<<20), true
	a := &Admission{Ledger: &hub.Ledger{CPUs: 8, MemoryMB: 16384}, Need: hub.Capacity{CPUs: 2, MemoryMB: 2048},
		MemAvail: func() (int64, bool) { return avail, known }}
	if n := a.FreeSlots(10); n != 4 {
		t.Fatalf("8 CPUs / 2: 4, got %d", n)
	}
	if n := a.FreeSlots(3); n != 3 {
		t.Fatalf("capped at limit: 3, got %d", n)
	}
	for _, k := range []string{"a", "b", "c"} {
		if ref := a.Admit(hub.Request{Key: k, Need: hub.Capacity{CPUs: 4, MemoryMB: 10240}}); ref != nil {
			t.Fatalf("admit %s: %v", k, ref)
		}
	}
	if n := a.FreeSlots(10); n != 1 {
		t.Fatalf("3 mins booked: 1 left, got %d", n)
	}
	a.Force("d", hub.Capacity{CPUs: 99})
	if n := a.FreeSlots(10); n != 0 || a.Admit(hub.Request{Key: "e"}) == nil {
		t.Fatalf("full: %d", n)
	}
	a.Release("d")
	avail = 1024
	if n := a.FreeSlots(10); n != 0 {
		t.Fatalf("MemAvailable 1 GB < 2 GB min: 0, got %d", n)
	}
	if ref := a.Admit(hub.Request{Key: "f"}); ref == nil || !strings.Contains(ref.Reason, "memAvailable") {
		t.Fatalf("memAvailable refusal: %v", ref)
	}
	known = false
	if n := a.FreeSlots(10); n != 1 {
		t.Fatalf("MemAvailable unknown: ledger only (1), got %d", n)
	}
}

func TestFits(t *testing.T) {
	a := &Admission{Ledger: &hub.Ledger{CPUs: 8}, Need: hub.Capacity{CPUs: 2}}
	if Fits(admCfg(t, ""), a) != nil || Fits(admCfg(t, "runner: {resources: {advertise: admittable}}\n"), nil) != nil {
		t.Fatal("advertise max or no min: no Fits")
	}
	f := Fits(admCfg(t, "runner: {resources: {advertise: admittable}}\n"), a)
	if f == nil || f() != 4 {
		t.Fatal("admittable: free slots")
	}
}
