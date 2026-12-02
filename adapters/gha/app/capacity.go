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
// Capacity.short): only what need asks for counts.
func short(need, free hub.Capacity) []string {
	var s []string
	if need.CPUs > 0 && need.CPUs > free.CPUs+1e-9 {
		s = append(s, "cpus")
	}
	if need.MemoryMB > 0 && need.MemoryMB > free.MemoryMB {
		s = append(s, "memory")
	}
	if need.DiskMB > 0 && need.DiskMB > free.DiskMB {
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
