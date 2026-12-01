package config

import (
	"errors"
	"fmt"
	"strings"
)

// Unported lists the keys (exact, or a prefix ending in ".") whose feature
// the adapter does not have yet (PARITY.md). Features a runtime declares
// (runtime.Capabilities: volumes, disk cap, floors, IO limits, sticky) are
// refused by the runtime check instead.
var Unported = []string{
	"config.",
	"metrics.runLabels", "metrics.exemplars", "metrics.nativeHistograms", "metrics.perRun.",
	"runner.priority",
}

// CheckPorted refuses a resolved config that needs a feature the adapter
// has not ported: an Unported key away from its default, or more than one
// profile. Fail closed: nothing runs without a feature it was configured for.
func CheckPorted(r *Resolved) error {
	if len(r.Profiles) != 1 {
		return fmt.Errorf("aux profiles: not ported to sandbox-adapter-gha yet (one profile per process; have %s)", strings.Join(r.Names(), ","))
	}
	def := Default()
	cfgs := []*Config{r.Profiles[0].Config}
	if r.rootCfg != nil {
		cfgs = append(cfgs, r.rootCfg)
	}
	var errs []error
	for _, o := range options {
		if !unported(o.key) {
			continue
		}
		for _, c := range cfgs {
			if o.get(c) != o.get(def) {
				errs = append(errs, fmt.Errorf("%s: not ported to sandbox-adapter-gha yet (PARITY.md)", o.key))
				break
			}
		}
	}
	return errors.Join(errs...)
}

func unported(key string) bool {
	for _, u := range Unported {
		if key == u || (strings.HasSuffix(u, ".") && strings.HasPrefix(key, u)) {
			return true
		}
	}
	return false
}
