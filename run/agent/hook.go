package agent

import (
	"context"

	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// Phases of an action's hooks: their events carry one; a job step's none.
const (
	PhasePre  = "pre"
	PhasePost = "post"
)

// hook is an action's pre or post script: it reports on the step that
// uses the action, with the phase set.
type hook struct {
	phase string
	index int // the job step
	step  *spec.Step
	act   *action
	cond  *spec.String // pre-if / post-if (nil: always())
	env   map[string]string
	run   usingRunner
}

// preFinder returns an action's pre hook: its runner, its condition and
// whether it has one.
type preFinder func(a *action) (usingRunner, *spec.String, bool)

// pres maps runs.using to its preFinder (registerPre).
var pres = map[string]preFinder{}

func registerPre(find preFinder, using ...string) {
	for _, u := range using {
		pres[u] = find
	}
}

var always = func() *spec.String {
	e, _ := expr.Parse("always()")
	return &spec.String{Value: "always()", Expr: &expr.Template{Parts: []expr.Part{{Expr: e, Src: "always()"}}}}
}()

// pre runs the pre hooks of the job's actions before its first step (as
// GitHub's "Set up job"). Actions that can't be loaded yet are left to
// their step, which reports why.
func (j *jobRun) pre(ctx context.Context) {
	for i, s := range j.req.Job.Steps {
		if s.Kind != "action" {
			continue
		}
		r := &stepRun{j: j, f: j.top, index: i + 1, step: s, masker: j.masker}
		if _, ok := r.native(); ok {
			continue
		}
		a, err := r.loadAction(ctx)
		if err != nil {
			continue
		}
		find, ok := pres[a.meta.Runs.Using]
		if !ok {
			continue
		}
		run, cond, ok := find(a)
		if !ok {
			continue
		}
		if r.env, err = eval.Map(s.Env, j.top.exprEnv(nil, "")); err != nil {
			continue
		}
		if a.inputs, err = r.actionInputs(a.meta); err != nil {
			continue
		}
		j.runHook(ctx, hook{phase: PhasePre, index: i + 1, step: s, act: a, cond: cond, env: r.env, run: run})
	}
}

// post runs the queued post hooks, newest first.
func (j *jobRun) post(ctx context.Context) {
	for i := len(j.posts) - 1; i >= 0; i-- {
		j.runHook(ctx, j.posts[i])
	}
}

// runHook runs h once if its condition holds; a failing hook fails the job.
func (j *jobRun) runHook(ctx context.Context, h hook) {
	f := j.top
	r := &stepRun{j: j, f: f, index: h.index, step: h.step, masker: j.masker, phase: h.phase, env: h.env}
	name := map[string]string{PhasePre: "Pre ", PhasePost: "Post "}[h.phase] + f.stepName(h.step)
	r.send(Event{Type: EvStepStart, Name: j.masker.Apply(name)})
	status := f.status
	if ctx.Err() != nil {
		status, ctx = Cancelled, context.WithoutCancel(ctx)
	}
	cond := h.cond
	if cond == nil || cond.Expr == nil && cond.Value == "" {
		cond = always
	}
	outcome, code := Skipped, 0
	run, err := eval.Cond(cond, f.exprEnv(h.env, status))
	switch {
	case err != nil:
		r.fail("%s-if: %v", h.phase, err)
		outcome = Failure
	case run:
		c, err := h.run(ctx, r, h.act)
		outcome, code = r.conclude(ctx, c, err), c
	}
	r.send(Event{Type: EvStepEnd, Outcome: outcome, Conclusion: outcome, ExitCode: code})
	if outcome == Failure && f.status != Failure {
		f.status, f.exitCode = Failure, code
	}
}
