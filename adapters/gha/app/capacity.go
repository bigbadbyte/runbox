package app

import (
	"bufio"
	"fmt"
	"io"
	"os"
	goruntime "runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/hub"
)

// Meminfo opens /proc/meminfo; tests replace it.
var Meminfo = func() (io.ReadCloser, error) { return os.Open("/proc/meminfo") }

// DiskDirs are where host.capacity.diskMB is detected: the free space of
// the first that exists (the runner disks' state directory, else Docker's
// root; gha-scaleset hostCapacity).
var DiskDirs = []string{"/var/lib/sandbox-adapter-gha", "/var/lib/docker", "/"}

// FreeDiskMB is the free space of dir's file system in MiB; tests replace it.
var FreeDiskMB = func(dir string) (int64, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize) >> 20, true
}

// HostCapacity is host.capacity (0 = detected: online CPUs, MemTotal, free
// disk of DiskDirs) minus host.reserve: what runner mins may book
// (gha-scaleset rfc GHA-011), never negative.
func HostCapacity(h config.HostConfig) hub.Capacity {
	c := h.Capacity
	if c.CPUs <= 0 {
		c.CPUs = float64(goruntime.NumCPU())
	}
	if c.MemoryMB <= 0 {
		c.MemoryMB, _ = meminfo("MemTotal:")
	}
	if c.DiskMB <= 0 {
		for _, d := range DiskDirs {
			if n, ok := FreeDiskMB(d); ok {
				c.DiskMB = n
				break
			}
		}
	}
	return hub.Capacity{CPUs: max(0, c.CPUs-h.Reserve.CPUs), MemoryMB: max(0, c.MemoryMB-h.Reserve.MemoryMB),
		DiskMB: max(0, c.DiskMB-h.Reserve.DiskMB)}
}

// short lists the resources where need doesn't fit into free (gha-scaleset
// needShort).
func short(need, free hub.Capacity) []string {
	var s []string
	if need.CPUs > free.CPUs+1e-9 {
		s = append(s, "cpus")
	}
	if need.MemoryMB > free.MemoryMB {
		s = append(s, "memory")
	}
	if need.DiskMB > free.DiskMB {
		s = append(s, "disk")
	}
	return s
}

func capString(c hub.Capacity) string {
	return fmt.Sprintf("cpus=%g memoryMB=%d diskMB=%d", c.CPUs, c.MemoryMB, c.DiskMB)
}

// MemAvailableMB is the kernel's MemAvailable in MiB; false if unreadable.
func MemAvailableMB() (int64, bool) { return meminfo("MemAvailable:") }

func meminfo(key string) (int64, bool) {
	f, err := Meminfo()
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fs := strings.Fields(sc.Text()); len(fs) >= 2 && fs[0] == key {
			kb, err := strconv.ParseInt(fs[1], 10, 64)
			return kb / 1024, err == nil
		}
	}
	return 0, false
}

// Admission books each runner's min (runner.resources.min) against the
// host's allocatable capacity, as gha-scaleset does, instead of the limits
// the hub would book. A runner also needs its min memory to be available
// now (MemAvailable), when that is known.
type Admission struct {
	Ledger   *hub.Ledger
	Need     hub.Capacity
	MemAvail func() (int64, bool) // nil = not checked
}

var _ hub.Admission = (*Admission)(nil)

// NewAdmission returns the admission for c, or nil when runner.resources.min
// is unset (no host limit; the hub books nothing that can fail). A min the
// host could never give is an error, as in gha-scaleset.
func NewAdmission(c *config.Config) (*Admission, error) {
	m := c.Run.Resources.Min
	need := hub.Capacity{CPUs: m.CPUs, MemoryMB: m.MemoryMB, DiskMB: m.DiskMB}
	if need == (hub.Capacity{}) {
		return nil, nil
	}
	alloc := HostCapacity(c.Host)
	if s := short(need, alloc); len(s) > 0 {
		return nil, fmt.Errorf("runner.resources.min (%s) exceeds what the host can give runners (%s) in %s; "+
			"lower the min, or raise host.capacity / lower host.reserve", capString(need), capString(alloc), strings.Join(s, ","))
	}
	l := &hub.Ledger{CPUs: alloc.CPUs, MemoryMB: alloc.MemoryMB, DiskMB: alloc.DiskMB}
	return &Admission{Ledger: l, Need: need, MemAvail: MemAvailableMB}, nil
}

// Admit implements hub.Admission.
func (a *Admission) Admit(req hub.Request) *hub.Refusal {
	if a.Need.MemoryMB > 0 && a.MemAvail != nil {
		if avail, ok := a.MemAvail(); ok && avail < a.Need.MemoryMB {
			return &hub.Refusal{Reason: fmt.Sprintf("memAvailable: need %dMB, available %dMB", a.Need.MemoryMB, avail),
				RetryAfter: hub.DefaultRetryAfter}
		}
	}
	req.Need = a.Need
	return a.Ledger.Admit(req)
}

// Force implements hub.Admission.
func (a *Admission) Force(key string, _ hub.Capacity) { a.Ledger.Force(key, a.Need) }

// Release implements hub.Admission.
func (a *Admission) Release(key string) { a.Ledger.Release(key) }

// FreeSlots is how many more runners could be admitted now, one after the
// other, capped at limit (the scaler's Fits).
func (a *Admission) FreeSlots(limit int) int {
	used := a.Ledger.Used()
	free := hub.Capacity{CPUs: a.Ledger.CPUs - used.CPUs, MemoryMB: a.Ledger.MemoryMB - used.MemoryMB, DiskMB: a.Ledger.DiskMB - used.DiskMB}
	if a.MemAvail != nil {
		if avail, ok := a.MemAvail(); ok {
			free.MemoryMB = min(free.MemoryMB, avail)
		}
	}
	n := limit
	if a.Need.CPUs > 0 {
		n = min(n, int(free.CPUs/a.Need.CPUs+1e-9))
	}
	if a.Need.MemoryMB > 0 {
		n = min(n, int(free.MemoryMB/a.Need.MemoryMB))
	}
	if a.Need.DiskMB > 0 {
		n = min(n, int(free.DiskMB/a.Need.DiskMB))
	}
	return max(0, n)
}

// AdvertiseAdmittable is runner.resources.advertise's "advertise what fits".
const AdvertiseAdmittable = "admittable"

// Fits is the scaler's Fits for c: nil (advertise maxRunners) unless
// runner.resources.advertise is admittable and a min is set (without one,
// admittable is the same as max, as in gha-scaleset).
func Fits(c *config.Config, a *Admission) func() int {
	if a == nil || c.Run.Resources.Advertise != AdvertiseAdmittable {
		return nil
	}
	return func() int { return a.FreeSlots(c.MaxRunners) }
}
