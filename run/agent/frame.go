package agent

import (
	"maps"

	"github.com/bigbadbyte/runbox/spec/expr"
)

// frame is a list of steps being run: the job's own, or a composite
// action's (RFC 006). Each has its own steps context, status and inputs;
// a composite's steps report on the step that uses the action (outer).
type frame struct {
	j        *jobRun
	steps    map[string]any    // the steps context
	status   string            // "" (success so far), Failure, Cancelled
	exitCode int               // the first failing step's
	contexts map[string]any    // replace the job's (an action's inputs, github)
	env      map[string]string // under each step's env (the action step's)
	outer    *stepRun          // nil: the job's own steps
	depth    int               // composite nesting
}

func newFrame(j *jobRun) *frame {
	return &frame{j: j, steps: map[string]any{}, contexts: map[string]any{}, env: map[string]string{}}
}

// context is a context of this frame, else the job's.
func (f *frame) context(name string) any {
	if v, ok := f.contexts[name]; ok {
		return v
	}
	return f.j.req.Contexts[name]
}

// exprEnv is what an expression sees: the executor's contexts (the
// frame's replacing them), secrets, env (the job's, the frame's, then
// extra), steps, job and runner.
func (f *frame) exprEnv(extra map[string]string, status string) *expr.Env {
	j := f.j
	ctx := make(map[string]any, len(j.req.Contexts)+6)
	for k, v := range j.req.Contexts {
		ctx[k] = v
	}
	for k, v := range f.contexts {
		ctx[k] = v
	}
	ctx["secrets"] = stringsToAny(j.cfg.Secrets)
	ctx["env"] = stringsToAny(merged(j.env, f.env, extra))
	steps := make(map[string]any, len(f.steps))
	for k, v := range f.steps {
		steps[k] = v
	}
	ctx["steps"] = steps
	job := map[string]any{} // the executor's (job.services from the runner), plus the status
	if base, ok := j.req.Contexts["job"].(map[string]any); ok {
		maps.Copy(job, base)
	}
	job["status"] = jobStatus(status)
	ctx["job"] = job
	re := j.runnerEnv()
	ctx["runner"] = map[string]any{"os": "Linux", "arch": runnerArch(), "temp": re["RUNNER_TEMP"], "tool_cache": re["RUNNER_TOOL_CACHE"]}
	return &expr.Env{Contexts: ctx, Status: status, HashFiles: j.hashFiles}
}

// merged is the maps' union, later ones winning.
func merged(layers ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range layers {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// stepState is steps.<id> (made on first use).
func (f *frame) stepState(id string) map[string]any {
	st, ok := f.steps[id].(map[string]any)
	if !ok {
		st = map[string]any{"outputs": map[string]any{}}
		f.steps[id] = st
	}
	return st
}
