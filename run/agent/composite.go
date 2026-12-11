package agent

import (
	"context"
	"fmt"

	"github.com/bigbadbyte/runbox/run/internal/eval"
)

// runComposite runs a composite action's steps inside the step that uses
// it, in their own frame: steps, inputs and github.action_path are the
// action's; the step's env is under theirs. The first failing step (not
// continue-on-error) fails the action; later steps run only if their if:
// says so. Then outputs.*.value become the step's outputs.
func runComposite(ctx context.Context, r *stepRun, a *action) (int, error) {
	if r.f.depth >= maxDepth {
		return 0, fmt.Errorf("uses: %s: composite actions nested deeper than %d", r.step.Uses.Value, maxDepth)
	}
	f := r.childFrame(a)
	for i, s := range a.meta.Runs.Steps {
		f.step(ctx, i+1, s)
	}
	env := f.exprEnv(nil, f.status)
	for _, k := range sortedKeys(a.meta.Outputs) {
		v, err := eval.String(a.meta.Outputs[k].Value, env)
		if err != nil {
			return 0, fmt.Errorf("outputs.%s: %w", k, err)
		}
		r.setOutput(k, v)
	}
	if f.status == Failure {
		return max(f.exitCode, 1), nil
	}
	return 0, nil
}

// childFrame is the frame of an action run by r.
func (r *stepRun) childFrame(a *action) *frame {
	f := newFrame(r.j)
	f.outer, f.depth, f.env = r, r.f.depth+1, merged(r.f.env, r.env)
	for k, v := range r.f.contexts {
		f.contexts[k] = v
	}
	gh := map[string]any{}
	if g, ok := r.f.context("github").(map[string]any); ok {
		for k, v := range g {
			gh[k] = v
		}
	}
	gh["action_path"], gh["action_repository"], gh["action_ref"] = a.dir, a.repo, a.ref
	f.contexts["github"] = gh
	f.contexts["inputs"] = stringsToAny(a.inputs)
	f.env["GITHUB_ACTION_PATH"] = a.dir
	return f
}
