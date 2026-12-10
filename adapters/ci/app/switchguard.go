package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bigbadbyte/runbox/engine"
)

// LabelGHAScalesetManaged marks the runner containers (and host runners'
// holders) gha-scaleset started.
const LabelGHAScalesetManaged = "io.bbb.gha-scaleset.managed"

// ContainerLister lists engine containers by label (engine.Containers).
type ContainerLister interface {
	List(ctx context.Context, match map[string]string) ([]engine.State, error)
}

// GHAScalesetRunners are the names of running containers gha-scaleset
// started, sorted.
func GHAScalesetRunners(ctx context.Context, l ContainerLister) ([]string, error) {
	cs, err := l.List(ctx, map[string]string{LabelGHAScalesetManaged: "true"})
	if err != nil {
		return nil, fmt.Errorf("list gha-scaleset runners: %w", err)
	}
	var out []string
	for _, c := range cs {
		if c.Running {
			out = append(out, c.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// CheckSwitched refuses to start while gha-scaleset's runners still run.
// The adapter can't adopt them (other labels), but they use the same name
// prefix, per-job volume slots and clone pools, so its stale cleanup would
// take their volumes away mid-job. Stop gha-scaleset first and let its
// busy runners finish (SWITCH.md).
func CheckSwitched(ctx context.Context, l ContainerLister) error {
	names, err := GHAScalesetRunners(ctx, l)
	if err != nil {
		return err
	}
	if len(names) > 0 {
		return fmt.Errorf("gha-scaleset runners still running: %s; stop gha-scaleset and let them finish "+
			"(docker ps --filter label=%s=true), see SWITCH.md", strings.Join(names, " "), LabelGHAScalesetManaged)
	}
	return nil
}
