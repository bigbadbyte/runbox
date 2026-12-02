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

func TestRealFreeDisk(t *testing.T) {
	if _, ok := FreeDiskMB(t.TempDir()); !ok {
		t.Fatal("temp dir")
	}
	if _, ok := FreeDiskMB("/nonexistent/x"); ok {
		t.Fatal("missing dir")
	}
}
