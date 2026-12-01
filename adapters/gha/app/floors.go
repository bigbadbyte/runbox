package app

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
)

// Floors are gha-scaleset's resource floors (rfc GHA-011, profile.go floors):
// runner.resources.min.cpus -> cpu.weight (1024 per CPU, at least 2) and an
// IO weight (100 per CPU, 10..1000); min.memoryMB -> memory.low. With
// admission on (a min set) and no CPU min, a runner still gets 0.1 CPU's
// weight. The IO weight needs the BFQ scheduler (bfq); without it Docker
// fails the container start, so it is dropped.
func Floors(r config.Resources, bfq bool) sandbox.Limits {
	c := r.Min.CPUs
	if c <= 0 && r.Guaranteed() {
		c = 0.1
	}
	var l sandbox.Limits
	if c > 0 {
		l.CPUShares = max(2, int64(c*1024+0.5))
		if bfq {
			l.IOWeight = uint16(min(1000, max(10, int64(c*100+0.5))))
		}
	}
	l.MemoryLowBytes = r.Min.MemoryMB << 20
	return l
}

// SysBlock is where BFQAvailable looks for block devices' schedulers.
var SysBlock = "/sys/block"

// BFQAvailable reports whether some block device uses the BFQ scheduler
// (only then does io.bfq.weight exist for containers).
func BFQAvailable() bool {
	m, _ := filepath.Glob(filepath.Join(SysBlock, "*", "queue", "scheduler"))
	for _, f := range m {
		if b, err := os.ReadFile(f); err == nil && strings.Contains(string(b), "[bfq]") {
			return true
		}
	}
	return false
}

// runnerLimits are the limits the hub's profile resources don't carry:
// floors, IO limits (with a device) and the cgroup parent.
func runnerLimits(r config.Resources, rh RunnerHost) sandbox.Limits {
	l := Floors(r, BFQAvailable())
	if rh.IODev != "" {
		l.IO = IOLimits(r.Max, rh.IODev)
	}
	l.Parent = rh.Slice
	return l
}

// withLimits copies floors, IO limits and the parent into a spec's limits.
func withLimits(l, x sandbox.Limits) sandbox.Limits {
	l.CPUShares, l.MemoryLowBytes, l.IOWeight, l.IO, l.Parent = x.CPUShares, x.MemoryLowBytes, x.IOWeight, x.IO, x.Parent
	return l
}
