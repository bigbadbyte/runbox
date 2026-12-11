package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
)

// maxDepth bounds composite actions using composite actions.
const maxDepth = 10

// ErrNoActionSource: a `uses: owner/repo@ref` step with no Config.Actions.
var ErrNoActionSource = errors.New("agent: no action source to fetch actions from")

// action is a fetched, parsed action for one step.
type action struct {
	meta   *spec.Action
	dir    string // holds action.yml (GITHUB_ACTION_PATH)
	repo   string // owner/repo ("": a local action)
	ref    string // the version asked for
	inputs map[string]string
	state  map[string]string // GITHUB_STATE, for its later scripts
	// postQueued: its post is queued (once, however often main is tried).
	postQueued bool
}

// usingRunner runs an action of one runs.using.
type usingRunner func(ctx context.Context, r *stepRun, a *action) (int, error)

// usings maps runs.using to runners (registerUsing).
var usings = map[string]usingRunner{}

// registerUsing adds a runner for runs.using values (add a runtime: a
// runner plus a registration). Duplicates panic.
func registerUsing(run usingRunner, using ...string) {
	for _, u := range using {
		if _, dup := usings[u]; dup {
			panic("agent: runs.using " + u + " registered twice")
		}
		usings[u] = run
	}
}

func init() {
	registerUsing(runComposite, "composite")
}

// runAction runs a `uses:` step: fetch the action, read its action.yml,
// resolve its inputs and run it by runs.using.
func runAction(ctx context.Context, r *stepRun) (int, error) {
	if run, ok := r.native(); ok {
		return run(ctx)
	}
	a, err := r.loadAction(ctx)
	if err != nil {
		return 0, err
	}
	run, ok := usings[a.meta.Runs.Using]
	if !ok {
		return 0, fmt.Errorf("uses: %s: actions using %q are not run by runbox yet", r.step.Uses.Value, a.meta.Runs.Using)
	}
	if a.inputs, err = r.actionInputs(a.meta); err != nil {
		return 0, err
	}
	return run(ctx, r, a)
}

// loadAction fetches the step's action (a local one: under the
// workspace). A job step's is loaded once: its pre, main and post share it.
func (r *stepRun) loadAction(ctx context.Context) (*action, error) {
	if a, ok := r.j.acts[r.step]; ok && r.f == r.j.top {
		return a, nil
	}
	a, err := r.fetchAction(ctx)
	if err == nil && r.f == r.j.top {
		r.j.acts[r.step] = a
	}
	return a, err
}

func (r *stepRun) fetchAction(ctx context.Context) (*action, error) {
	uses := r.step.Uses.Value
	a := &action{state: map[string]string{}}
	if r.step.Kind == "local" {
		a.dir = path.Join(r.j.cfg.Workdir, uses)
	} else {
		ref, err := actions.ParseRef(uses)
		if err != nil {
			return nil, err
		}
		if r.j.actions == nil {
			return nil, fmt.Errorf("uses: %s: %w", uses, ErrNoActionSource)
		}
		f, err := r.j.actions.Fetch(ctx, ref)
		if err != nil {
			return nil, err
		}
		a.dir, a.repo, a.ref = f.Dir, ref.Repository(), ref.Version
	}
	meta, ds, err := actions.Load(r.j.cfg.Host.ReadFile, a.dir)
	if err != nil {
		return nil, fmt.Errorf("uses: %s: %w", uses, err)
	}
	for _, d := range ds {
		r.send(Event{Type: EvAnnot, Level: "warning", Text: r.masker.Apply(d.String())})
	}
	a.meta = meta
	return a, nil
}

// actionInputs are with: (evaluated in the step's scope) over the
// inputs' defaults. As on GitHub, a missing required input and an
// unexpected one are warned, not refused: the action decides.
func (r *stepRun) actionInputs(meta *spec.Action) (map[string]string, error) {
	env := r.exprEnv()
	with, err := eval.Map(r.step.With, env)
	if err != nil {
		return nil, fmt.Errorf("with: %w", err)
	}
	out := map[string]string{}
	for _, k := range sortedKeys(meta.Inputs) {
		in := meta.Inputs[k]
		v, given := lookupFold(with, k)
		switch {
		case given:
			out[k] = v
		case in.Default != nil:
			if out[k], err = eval.String(*in.Default, env); err != nil {
				return nil, fmt.Errorf("inputs.%s: default: %w", k, err)
			}
		case in.Required:
			r.warn("Input required and not supplied: %s", k)
		}
		if given && in.Deprecated != "" {
			r.warn("Input '%s' has been deprecated with message: %s", k, in.Deprecated)
		}
	}
	if extra := unexpected(with, meta.Inputs); len(extra) > 0 {
		r.warn("Unexpected input(s) '%s', valid inputs are ['%s']", strings.Join(extra, "', '"),
			strings.Join(sortedKeys(meta.Inputs), "', '"))
	}
	return out, nil
}

func (r *stepRun) warn(format string, a ...any) {
	r.send(Event{Type: EvAnnot, Level: "warning", Text: r.masker.Apply(fmt.Sprintf(format, a...))})
}

// lookupFold finds k in m ignoring case (input names are case-insensitive).
func lookupFold(m map[string]string, k string) (string, bool) {
	if v, ok := m[k]; ok {
		return v, true
	}
	for mk, v := range m {
		if strings.EqualFold(mk, k) {
			return v, true
		}
	}
	return "", false
}

func unexpected(with map[string]string, inputs map[string]spec.ActionInput) []string {
	var out []string
	for k := range with {
		known := false
		for in := range inputs {
			known = known || strings.EqualFold(in, k)
		}
		if !known {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
