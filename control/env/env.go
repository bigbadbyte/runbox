// Package env is where deployment environments (jobs.<id>.environment,
// RFC 007) are configured: the branches that may deploy to each and who
// must approve its runs first. Values scoped to an environment live in the
// kv stores (kv.KindEnvironment).
package env

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/bigbadbyte/runbox/control/trigger"
)

// Rules are an environment's protection rules. The zero Rules protect
// nothing (as GitHub's environment made on first use).
type Rules struct {
	// Branches: only runs whose ref is one of these branches or tags (glob
	// patterns, as on.push.branches) may use it; none: any ref.
	Branches []string `json:"branches,omitempty"`
	// Reviewers: a run using it waits until one of these principals (or an
	// admin) approves it; none: no approval.
	Reviewers []string `json:"reviewers,omitempty"`
}

// Environments is the environment configuration port.
type Environments interface {
	// Get returns name's rules (unknown: the zero Rules).
	Get(ctx context.Context, name string) (Rules, error)
}

// Allows reports whether a run at ref (refs/heads/… or refs/tags/…) may
// use the environment. With branches set, a run without a ref may not.
func (r Rules) Allows(ref string) bool {
	if len(r.Branches) == 0 {
		return true
	}
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok {
		name, ok = strings.CutPrefix(ref, "refs/tags/")
	}
	if !ok {
		return false
	}
	return slices.ContainsFunc(r.Branches, func(p string) bool { return trigger.Glob(p, name) })
}

// NeedsReview reports whether runs using the environment wait for approval.
func (r Rules) NeedsReview() bool { return len(r.Reviewers) > 0 }

// Reviewer reports whether principal may approve or reject runs using the
// environment (admin: any).
func (r Rules) Reviewer(principal string, admin bool) bool {
	return admin || slices.Contains(r.Reviewers, principal)
}

// File is Environments in a JSON file ({"prod": {"branches": [...],
// "reviewers": [...]}}), read on each use so edits apply without a restart.
type File struct{ Path string }

func (f File) Get(_ context.Context, name string) (Rules, error) {
	all, err := f.Load()
	if err != nil {
		return Rules{}, err
	}
	return all[name], nil
}

// Load reads every environment in the file.
func (f File) Load() (map[string]Rules, error) {
	raw, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, err
	}
	var out map[string]Rules
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("environments file %s: %w", f.Path, err)
	}
	return out, nil
}

// Static is Environments in memory.
type Static map[string]Rules

func (s Static) Get(_ context.Context, name string) (Rules, error) { return s[name], nil }
