package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/bigbadbyte/runbox/spec"
)

// EnvNode names the Node binary for JavaScript actions ("": node on PATH).
const EnvNode = "RUNBOX_NODE"

func init() {
	registerUsing(runNode, spec.NodeVersions...)
	registerPre(nodePre, spec.NodeVersions...)
}

// runNode runs a JavaScript action's main; its post (if any) is queued
// first, so it runs at the job's end even when main fails.
func runNode(ctx context.Context, r *stepRun, a *action) (int, error) {
	if p := a.meta.Runs.Post; p != "" && !a.postQueued {
		a.postQueued = true
		r.j.posts = append(r.j.posts, hook{phase: "post", index: r.topIndex(), step: r.step, act: a,
			cond: a.meta.Runs.PostIf, env: merged(r.f.env, r.env), run: nodeScript(p)})
	}
	return runNodeScript(ctx, r, a, a.meta.Runs.Main)
}

// nodePre is a JavaScript action's pre, if it has one.
func nodePre(a *action) (usingRunner, *spec.String, bool) {
	if a.meta.Runs.Pre == "" {
		return nil, nil, false
	}
	return nodeScript(a.meta.Runs.Pre), a.meta.Runs.PreIf, true
}

func nodeScript(script string) usingRunner {
	return func(ctx context.Context, r *stepRun, a *action) (int, error) { return runNodeScript(ctx, r, a, script) }
}

// runNodeScript runs `node <action dir>/<script>` in the workspace with
// the action's INPUT_*, STATE_* and GITHUB_ACTION_* and the file commands.
func runNodeScript(ctx context.Context, r *stepRun, a *action, script string) (int, error) {
	r.act, r.extra = a, nodeEnv(a)
	if err := r.openFiles(); err != nil {
		return 0, err
	}
	defer r.closeFiles()
	node := r.j.cfg.BaseEnv[EnvNode]
	if node == "" {
		node = "node"
	}
	code, err := r.exec(ctx, Proc{Args: []string{node, path.Join(a.dir, script)}, Dir: r.j.cfg.Workdir})
	var se *startError
	if errors.As(err, &se) {
		err = fmt.Errorf("%w (JavaScript actions need Node: set %s or put node on the box's PATH)", err, EnvNode)
	}
	if ferr := r.applyFiles(); ferr != nil && err == nil {
		err = ferr
	}
	return code, err
}

// nodeEnv is what a JavaScript action reads: inputs as INPUT_<NAME>
// (upper case, spaces as _), saved state as STATE_<name>.
func nodeEnv(a *action) map[string]string {
	env := map[string]string{"GITHUB_ACTION_PATH": a.dir, "GITHUB_ACTION_REPOSITORY": a.repo, "GITHUB_ACTION_REF": a.ref}
	for k, v := range a.inputs {
		env["INPUT_"+strings.ToUpper(strings.ReplaceAll(k, " ", "_"))] = v
	}
	for k, v := range a.state {
		env["STATE_"+k] = v
	}
	return env
}

// applyState keeps GITHUB_STATE for the action's later scripts (a run:
// step has none: ignored, as on GitHub).
func applyState(r *stepRun, s string) error {
	kv, err := ParseKeyValues(s)
	if err != nil || r.act == nil {
		return err
	}
	for k, v := range kv {
		r.act.state[k] = v
	}
	return nil
}

// topIndex is the job step r runs in (a composite's step: the outermost).
func (r *stepRun) topIndex() int {
	for r.f.outer != nil {
		r = r.f.outer
	}
	return r.index
}
