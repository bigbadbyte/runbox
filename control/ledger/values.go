package ledger

import (
	"context"
	"fmt"
	"slices"

	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/spec"
)

// Values are what a run's expressions read besides its inputs: the vars
// context and the secrets its jobs may see. Environments holds the values
// of the jobs that run in a deployment environment (RFC 007), by
// environment name: the run's with that environment's scope on top.
type Values struct {
	Vars         map[string]string
	Secrets      map[string]string
	Environments map[string]EnvValues
}

// EnvValues are an environment's jobs' vars and secrets.
type EnvValues struct {
	Vars    map[string]string
	Secrets map[string]string
}

// Values reads the leased run's vars (all of them) and secrets: those its
// jobs declare (secrets:), or all of them if a job declares none (GitHub's
// rule; the agent narrows them per job); an untrusted run gets none. Only
// the lease holder gets them. A store with scopes (kv.Scopes) adds the
// run's workflow scope on top of the global values (QUESTIONS.md Q35),
// and for jobs in an environment that environment's scope on top of that.
func (s Local) Values(ctx context.Context, l sched.Lease) (Values, error) {
	if err := s.Queue.Holds(l); err != nil {
		return Values{}, err
	}
	run, err := s.Store.GetRun(ctx, l.ID)
	if err != nil {
		return Values{}, err
	}
	wf, ds := spec.Parse(run.Workflow, run.Source)
	if ds.HasErrors() {
		return Values{}, fmt.Errorf("workflow: %s", ds.Errors())
	}
	scopes := runScopes(run)
	v, err := s.values(ctx, run, wf, scopes, "")
	if err != nil {
		return Values{}, err
	}
	out := Values{Vars: v.Vars, Secrets: v.Secrets}
	for _, name := range environments(run) {
		sc := kv.Scope{Kind: kv.KindEnvironment, Name: name}
		if kv.CheckScope(sc) != nil {
			continue
		}
		if out.Environments == nil {
			out.Environments = map[string]EnvValues{}
		}
		if out.Environments[name], err = s.values(ctx, run, wf, append(slices.Clone(scopes), sc), name); err != nil {
			return Values{}, err
		}
	}
	return out, nil
}

// values reads the vars and secrets of the run's jobs in environment env
// ("": all its jobs) with scopes over the global values.
func (s Local) values(ctx context.Context, run store.Run, wf *spec.Workflow, scopes []kv.Scope, env string) (EnvValues, error) {
	var out EnvValues
	var err error
	if out.Vars, err = read(ctx, s.Vars, nil, scopes); err != nil {
		return EnvValues{}, err
	}
	names := secretNames(run, wf, env)
	if run.Untrusted {
		names = []string{}
	}
	if out.Secrets, err = read(ctx, s.Secrets, names, scopes); err != nil {
		return EnvValues{}, err
	}
	return out, nil
}

func read(ctx context.Context, st kv.Store, names []string, scopes []kv.Scope) (map[string]string, error) {
	if st == nil || (names != nil && len(names) == 0) {
		return map[string]string{}, nil
	}
	return kv.Merged(ctx, st, names, scopes...)
}

// runScopes are the scopes whose values the run reads over the global ones:
// its workflow's (none if its name can't name a scope, e.g. a file path).
func runScopes(run store.Run) []kv.Scope {
	sc := kv.Scope{Kind: kv.KindWorkflow, Name: run.Workflow}
	if kv.CheckScope(sc) != nil {
		return nil
	}
	return []kv.Scope{sc}
}

// environments are the distinct environments of the run's jobs (those an
// environment refused get none of its values).
func environments(run store.Run) []string {
	var out []string
	for _, j := range run.Jobs {
		if j.Environment != "" && j.Refused == "" && !slices.Contains(out, j.Environment) {
			out = append(out, j.Environment)
		}
	}
	return out
}

// secretNames is the union of the declared secrets of the run's jobs in
// environment env ("": every job); nil: a job declares none, so it may
// see all.
func secretNames(run store.Run, wf *spec.Workflow, env string) []string {
	names := []string{}
	for _, j := range run.Jobs {
		job := wf.Job(j.Name)
		if job == nil || (env != "" && j.Environment != env) {
			continue
		}
		if job.Ext.Secrets == nil {
			return nil
		}
		for _, s := range job.Ext.Secrets {
			if !slices.Contains(names, s.Value) {
				names = append(names, s.Value)
			}
		}
	}
	return names
}
