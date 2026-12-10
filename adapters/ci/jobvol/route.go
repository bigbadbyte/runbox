package jobvol

import (
	"fmt"
	"slices"
	"strings"
)

// ByPrefix routes a runner's operations to its profile's Manager, chosen
// by the runner's name prefix (profiles' prefixes never overlap).
type ByPrefix map[string]Manager

var _ Manager = ByPrefix{}

func (b ByPrefix) of(runner string) (Manager, error) {
	for p, m := range b {
		if strings.HasPrefix(runner, p) {
			return m, nil
		}
	}
	return nil, fmt.Errorf("runner %q: no profile with per-job volumes", runner)
}

// Prepare implements Manager.
func (b ByPrefix) Prepare(runner string) error {
	m, err := b.of(runner)
	if err != nil {
		return err
	}
	return m.Prepare(runner)
}

// Attach implements Manager.
func (b ByPrefix) Attach(runner, kind string, key []string, pid int) (string, error) {
	m, err := b.of(runner)
	if err != nil {
		return "", err
	}
	return m.Attach(runner, kind, key, pid)
}

// Release implements Manager.
func (b ByPrefix) Release(runner string) error {
	m, err := b.of(runner)
	if err != nil {
		return err
	}
	return m.Release(runner)
}

// Slots implements Manager: every profile's, each once, sorted.
func (b ByPrefix) Slots() ([]string, error) {
	var out []string
	for _, m := range b {
		names, err := m.Slots()
		if err != nil {
			return nil, err
		}
		out = append(out, names...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
