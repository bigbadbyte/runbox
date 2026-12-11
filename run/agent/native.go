package agent

import (
	"context"
	"strings"

	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/run/internal/eval"
)

// nativeRunner runs an action natively, given the step's evaluated with:.
type nativeRunner func(ctx context.Context, r *stepRun, with map[string]string) (int, error)

// native replaces an action (any version) with runbox's own runner.
type native struct {
	inputs []string // the action's inputs (others are warned, as on GitHub)
	// accepts: the native runner does what the step asks (false: the real
	// action runs, so nothing the action does is lost).
	accepts func(r *stepRun, with map[string]string) bool
	run     nativeRunner
}

// natives maps owner/repo (lower case) to its native runner (registerNative).
var natives = map[string]native{}

// registerNative adds a native runner for an action (add one: a runner
// plus a registration). Duplicates panic.
func registerNative(repo string, n native) {
	k := strings.ToLower(repo)
	if _, dup := natives[k]; dup {
		panic("agent: native " + repo + " registered twice")
	}
	natives[k] = n
}

// native is the runner replacing the step's action, if one does (and
// Config.NoNative is unset).
func (r *stepRun) native() (func(ctx context.Context) (int, error), bool) {
	if r.j.cfg.NoNative || r.step.Kind != "action" {
		return nil, false
	}
	ref, err := actions.ParseRef(r.step.Uses.Value)
	if err != nil || ref.Path != "" {
		return nil, false
	}
	n, ok := natives[strings.ToLower(ref.Repository())]
	if !ok {
		return nil, false
	}
	with, err := eval.Map(r.step.With, r.exprEnv())
	if err != nil || !n.accepts(r, with) {
		return nil, false
	}
	return func(ctx context.Context) (int, error) {
		known := map[string]bool{}
		for _, k := range n.inputs {
			known[strings.ToLower(k)] = true
		}
		var extra []string
		for _, k := range sortedKeys(with) {
			if !known[strings.ToLower(k)] {
				extra = append(extra, k)
			}
		}
		if len(extra) > 0 {
			r.warn("Unexpected input(s) '%s', valid inputs are ['%s']", strings.Join(extra, "', '"), strings.Join(n.inputs, "', '"))
		}
		return n.run(ctx, r, with)
	}, true
}

// github is a string of the frame's github context ("" if unset).
func (r *stepRun) github(key string) string {
	gh, _ := r.f.context("github").(map[string]any)
	s, _ := gh[key].(string)
	return s
}
