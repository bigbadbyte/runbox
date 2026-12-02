package rundisk

import (
	"fmt"
	"slices"
	"strings"
)

// ByPrefix routes a runner's disk to its profile's Manager, chosen by the
// runner's name prefix (profiles' prefixes never overlap).
type ByPrefix map[string]Manager

var _ Manager = ByPrefix{}

func (b ByPrefix) of(runner string) (Manager, error) {
	for p, m := range b {
		if strings.HasPrefix(runner, p) {
			return m, nil
		}
	}
	return nil, fmt.Errorf("runner %q: no profile with a disk cap", runner)
}

// Prepare implements Manager.
func (b ByPrefix) Prepare(runner string) error {
	m, err := b.of(runner)
	if err != nil {
		return err
	}
	return m.Prepare(runner)
}

// Release implements Manager.
func (b ByPrefix) Release(runner string) error {
	m, err := b.of(runner)
	if err != nil {
		return err
	}
	return m.Release(runner)
}

// Disks implements Manager: every profile's, each once, sorted.
func (b ByPrefix) Disks() ([]string, error) {
	var out []string
	for _, m := range b {
		names, err := m.Disks()
		if err != nil {
			return nil, err
		}
		out = append(out, names...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
