package spec

import (
	"strings"

	"github.com/bigbadbyte/runbox/spec/expr"
)

// scopeID names where an expression appears; it decides the contexts it
// may use (GitHub's "context availability" table, slightly simplified:
// every job-level key gets the job contexts plus secrets).
type scopeID uint8

const (
	scWorkflow    scopeID = iota // name, run-name, concurrency
	scWorkflowEnv                // top-level env, defaults
	scJobIf                      // jobs.<id>.if
	scStrategy                   // jobs.<id>.strategy
	scJob                        // other job keys
	scJobOutputs                 // jobs.<id>.outputs, environment.url
	scStepIf                     // steps[*].if
	scStep                       // other step keys
	scCallOutputs                // on.workflow_call.outputs.*.value
)

var scopeContexts = [...][]string{
	scWorkflow:    {"github", "runbox", "inputs", "vars"},
	scWorkflowEnv: {"github", "runbox", "inputs", "vars", "secrets"},
	scJobIf:       {"github", "runbox", "inputs", "vars", "needs"},
	scStrategy:    {"github", "runbox", "inputs", "vars", "needs"},
	scJob:         {"github", "runbox", "inputs", "vars", "needs", "strategy", "matrix", "secrets"},
	scJobOutputs:  {"github", "runbox", "inputs", "vars", "needs", "strategy", "matrix", "secrets", "job", "runner", "env", "steps"},
	scStepIf:      {"github", "runbox", "inputs", "vars", "needs", "strategy", "matrix", "job", "runner", "env", "steps"},
	scCallOutputs: {"github", "runbox", "inputs", "vars", "jobs"},
	scStep:        {"github", "runbox", "inputs", "vars", "needs", "strategy", "matrix", "secrets", "job", "runner", "env", "steps"},
}

// checkPending type-checks every queued expression now that all jobs are
// known (needs, matrix and steps are narrowed to what the job declares).
func (d *Decoder) checkPending() {
	for _, p := range d.pending {
		steps := p.steps
		if p.scope == scJobOutputs {
			steps = stepIDs(p.job)
		}
		allowed := scopeContexts[p.scope]
		if d.scopes != nil {
			allowed = d.scopes[p.scope]
		}
		sc := &expr.Scope{
			Allowed: allowed,
			Status:  p.scope == scJobIf || p.scope == scStepIf,
			Types:   jobTypes(p.job, steps),
		}
		_, errs := expr.CheckTemplate(p.tmpl, sc)
		for _, e := range errs {
			d.Errorf(d.offsetPos(p.node, e.Pos), "expression: %s", e.Msg)
		}
	}
	d.pending = nil
}

// jobTypes narrows needs, matrix and steps for a job; steps lists the ids
// of the steps before the expression's step.
func jobTypes(j *Job, steps []string) map[string]*expr.Type {
	if j == nil {
		return nil
	}
	needs := map[string]*expr.Type{}
	need, _ := expr.ContextType("needs")
	for _, n := range j.Needs {
		needs[n.Value] = need.Elem
	}
	stepT, _ := expr.ContextType("steps")
	ids := map[string]*expr.Type{}
	for _, id := range steps {
		ids[id] = stepT.Elem
	}
	return map[string]*expr.Type{
		"needs":  expr.ObjectOf(needs),
		"steps":  expr.ObjectOf(ids),
		"matrix": matrixType(j.Strategy),
	}
}

// matrixType is a closed object of the literal matrix dimensions; an
// expression matrix, include or from: makes it open.
func matrixType(s *Strategy) *expr.Type {
	if s == nil || s.Matrix == nil {
		return expr.ObjectOf(nil)
	}
	m := s.Matrix
	if m.Expr != nil || m.From != nil || len(m.Include) > 0 || hasExprDim(m) {
		return expr.MapOf(expr.Any)
	}
	fields := map[string]*expr.Type{}
	for k := range m.Dims {
		fields[k] = expr.Any
	}
	return expr.ObjectOf(fields)
}

func hasExprDim(m *Matrix) bool {
	for _, v := range m.Dims {
		if s, ok := v.(string); ok && strings.Contains(s, "${{") {
			return true
		}
	}
	return false
}

func init() {
	expr.RegisterContext("jobs", expr.MapOf(expr.ObjectOf(map[string]*expr.Type{
		"outputs": expr.MapOf(expr.String), "result": expr.String,
	})))
}

func stepIDs(j *Job) []string {
	var out []string
	for _, s := range j.Steps {
		if s.ID.Value != "" {
			out = append(out, s.ID.Value)
		}
	}
	return out
}
