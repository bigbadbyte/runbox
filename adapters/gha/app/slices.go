package app

import (
	"fmt"
	"log/slog"
	"os/exec"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/slices"
)

// SlicesUsed: runners need their own slices when limits.* are set, or when
// a runner has a min (memory.low only protects inside a protected parent;
// cpu.weight of all runners vs system.slice). gha-scaleset limitsUsed.
func SlicesUsed(res *config.Resolved) bool {
	if res.Limits.CPUs > 0 || res.Limits.MemoryMB > 0 {
		return true
	}
	for _, p := range res.Profiles {
		if p.Config.Limits.CPUs > 0 || p.Config.Limits.MemoryMB > 0 || p.Config.Run.Resources.Guaranteed() {
			return true
		}
	}
	return false
}

// RunnerSlice is the cgroup parent of the (single) profile's runners, or ""
// when no slices are used (Docker's default cgroup, as gha-scaleset).
func RunnerSlice(res *config.Resolved) string {
	if !SlicesUsed(res) {
		return ""
	}
	return slices.ProfileSlice(res.Profiles[0].ID)
}

// SlicesProtection: the root slice's memory.low = allocatable memory and
// cpu.weight = 100 x allocatable/reserved CPUs (vs system.slice at 100);
// profile slices pass protection down (MemoryLow=infinity). Zero when no
// profile has a min. gha-scaleset slicesProtection.
func SlicesProtection(res *config.Resolved) (rootLowMB, rootWeight, profileLowMB int64) {
	guaranteed := false
	for _, p := range res.Profiles {
		guaranteed = guaranteed || p.Config.Run.Resources.Guaranteed()
	}
	if !guaranteed {
		return 0, 0, 0
	}
	alloc := HostCapacity(res.Host)
	rootLowMB, profileLowMB = alloc.MemoryMB, -1
	if r := res.Host.Reserve.CPUs; r > 0 && alloc.CPUs > 0 {
		rootWeight = min(10000, max(1, int64(100*alloc.CPUs/r+0.5)))
	}
	return rootLowMB, rootWeight, profileLowMB
}

// Systemctl runs systemctl on the host.
func Systemctl(args ...string) error {
	out, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// SetupSlices writes and (re)starts gha-runners.slice and the profile's
// sub-slice (root phase); nothing without limits or mins. gha-scaleset
// setupSlices.
func SetupSlices(res *config.Resolved, x slices.Exec, log *slog.Logger) error {
	if !SlicesUsed(res) {
		return nil
	}
	rootLow, rootWeight, profLow := SlicesProtection(res)
	pl := map[string]slices.Limits{}
	for _, p := range res.Profiles {
		pl[p.ID] = slices.Limits{CPUs: p.Config.Limits.CPUs, MemoryMB: p.Config.Limits.MemoryMB, MemoryLowMB: profLow}
	}
	root := slices.Limits{CPUs: res.Limits.CPUs, MemoryMB: res.Limits.MemoryMB, MemoryLowMB: rootLow, CPUWeight: rootWeight}
	if _, err := slices.Ensure(x, root, pl); err != nil {
		return fmt.Errorf("runner slices: %w", err)
	}
	log.Info("runner slices", "root", slices.Root, "cpus", res.Limits.CPUs, "memoryMB", res.Limits.MemoryMB,
		"memoryLowMB", rootLow, "cpuWeight", rootWeight)
	return nil
}
