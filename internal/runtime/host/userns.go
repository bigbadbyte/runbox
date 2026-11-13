// rfc GHA-026 phase 5: a host runner in its own user namespace.
//
// The runner's root (uid 0) is mapped to an unprivileged host range; its
// capabilities count only for things its namespaces own (its mounts, its
// network, its pids, its cgroup subtree). Host-wide files (/proc/sys, /sys,
// sysrq) stay unwritable because their owner (host root) is not mapped.
// A job that wants to escape has no host uid to escape to.
//
// The range is chosen per runner: base + slot * 65536, starting at
// subuidEnd (the first id no other tool hands out). The root parent writes
// the maps (kernel side), so no /etc/subuid entry and no newuidmap is
// needed; the ranges are still recorded in /etc/subuid (deploy/install.sh)
// so other tools (Sysbox, rootless Docker) do not hand out the same ids.

package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Userns: how a host runner's user namespace is set up.
type Userns struct {
	// Enabled: this profile's runners run in a user namespace.
	Enabled bool
	// Base: the first host uid of the first range (0 = subuidEnd, after
	// every /etc/subuid entry). Each range is 65536 ids.
	Base int
	// Slots: how many concurrent ranges to hand out (1..64). A runner
	// takes the next free one; a range is freed when its runner is removed.
	Slots int
}

// Range is one runner's uid/gid range.
type Range struct {
	UIDBase int // first host uid this runner maps
	UIDSize int // 65536
}

// subuidDir is where subuid/subgid live ("/etc"); a variable so tests can
// point it at a temp dir.
var subuidDir = "/etc"

// subuidEnd: the first host uid no /etc/subuid entry hands out (rounded up
// to a 65536 boundary so our ranges never overlap a hand-out).
func subuidEnd() int { return subuidEndFrom(subuidDir) }

func subuidEndFrom(dir string) int {
	max := 0
	for _, f := range []string{filepath.Join(dir, "subuid"), filepath.Join(dir, "subgid")} {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			p := strings.Split(line, ":")
			if len(p) != 3 {
				continue
			}
			start, _ := strconv.Atoi(p[1])
			size, _ := strconv.Atoi(p[2])
			if end := start + size; end > max {
				max = end
			}
		}
	}
	if max == 0 {
		return 65536 // no subuid entries at all: start above the 0-65535 user range
	}
	// Round up to a 65536 boundary so a range never starts inside a hand-out.
	return (max + 65535) / 65536 * 65536
}

// ranges: the Slots ranges of u.
func (u Userns) ranges() []Range {
	base := u.Base
	if base == 0 {
		base = subuidEnd()
	}
	slots := u.Slots
	if slots == 0 {
		slots = 8
	}
	out := make([]Range, 0, slots)
	for i := 0; i < slots; i++ {
		out = append(out, Range{UIDBase: base + i*65536, UIDSize: 65536})
	}
	return out
}

// RangeFor returns the runner's range: the one matching its slot file, or
// the first free one. The slot file is written by the caller (PrepareRoot)
// so a range survives a daemon restart (the runner's directory carries it).
func (u Userns) RangeFor(runner string) (Range, error) {
	rs := u.ranges()
	dir := runnerDir(runner)
	// A runner that already started keeps its range (daemon restart).
	if b, err := os.ReadFile(filepath.Join(dir, "userns-slot")); err == nil {
		if slot, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && slot >= 0 && slot < len(rs) {
			return rs[slot], nil
		}
	}
	used, err := usedRanges()
	if err != nil {
		return Range{}, err
	}
	for i, r := range rs {
		if !used[i] {
			return r, nil
		}
	}
	return Range{}, fmt.Errorf("runner.sandbox.host.userns: no free range (%d slots)", len(rs))
}

// usedRanges: which slots are taken (a userns-slot file in a runner's dir).
// slotOf: which range slot a base uid belongs to (for the slot file).
func slotOf(base int) int {
	return (base - subuidEnd()) / 65536
}

func usedRanges() (map[int]bool, error) {
	out := map[int]bool{}
	es, err := os.ReadDir(filepath.Join(Dir, "runners"))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	for _, e := range es {
		if !e.IsDir() {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(Dir, "runners", e.Name(), "userns-slot")); err == nil {
			if slot, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				out[slot] = true
			}
		}
	}
	return out, nil
}
