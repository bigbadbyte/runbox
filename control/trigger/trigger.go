// Package trigger fires registered workflows on events (RFC 009 slice 5):
// `on.schedule` from a clock (Cron) and forge webhooks (Forge, Dispatch).
// It only decides what fires; a Submitter (the API server) makes the runs.
package trigger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/spec"
)

// Fire asks for a run of a registered workflow version.
type Fire struct {
	// ID is the run's ID, derived from what fired it so the same slot or
	// delivery fires once (the store refuses a second run with store.ErrExists).
	ID                string
	Workflow, Version string
	Event             string         // github.event_name
	Payload           map[string]any // merged into the github context
	Untrusted         bool           // no secrets; only isolating workers
}

// Submitter makes the run a Fire asks for.
type Submitter interface {
	Fire(ctx context.Context, f Fire) error
}

// Registered is the newest version of a registered workflow, parsed.
type Registered struct {
	Name, Version string
	Workflow      *spec.Workflow
}

// Newest lists the newest version of each registered workflow (only, when
// not ""). Versions that don't parse any more are skipped.
func Newest(ctx context.Context, reg store.Workflows, only string) ([]Registered, error) {
	list, err := reg.ListWorkflows(ctx, only)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []Registered
	for _, w := range list {
		if seen[w.Name] {
			continue
		}
		seen[w.Name] = true
		full, err := reg.GetWorkflow(ctx, w.Name, w.Version)
		if err != nil {
			return nil, err
		}
		if wf, ds := spec.Parse(w.Name, full.Source); !ds.HasErrors() {
			out = append(out, Registered{Name: w.Name, Version: w.Version, Workflow: wf})
		}
	}
	return out, nil
}

// fire submits f; a run that already exists (this slot or delivery fired
// before) is no error.
func fire(ctx context.Context, sub Submitter, f Fire) error {
	if err := sub.Fire(ctx, f); err != nil && !errors.Is(err, store.ErrExists) {
		return err
	}
	return nil
}

// runID derives a run ID from the parts that identify a firing.
func runID(kind string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(append([]string{kind}, parts...), "\n")))
	return kind + "-" + hex.EncodeToString(sum[:12])
}
