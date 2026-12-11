package ledger

import (
	"context"
	"fmt"

	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/spec"
)

// Values are what a run's expressions read besides its inputs: the vars
// context and the secrets its jobs may see.
type Values struct {
	Vars    map[string]string
	Secrets map[string]string
}

// Values reads the leased run's vars (all of them) and secrets: those its
// jobs declare (secrets:), or all of them if a job declares none (GitHub's
// rule; the agent narrows them per job); an untrusted run gets none. Only
// the lease holder gets them. A store with scopes (kv.Scopes) adds the
// run's workflow scope on top of the global values (QUESTIONS.md Q35).
func (s Local) Values(ctx context.Context, l sched.Lease) (Values, error) {
	if err := s.Queue.Holds(l); err != nil {
		return Values{}, err
	}
	run, err := s.Store.GetRun(ctx, l.ID)
	if err != nil {
		return Values{}, err
	}
	var out Values
	scopes := runScopes(run)
	if out.Vars, err = read(ctx, s.Vars, nil, scopes); err != nil {
		return Values{}, err
	}
	names, err := secretNames(run)
	if err != nil {
		return Values{}, err
	}
	if run.Untrusted {
		names = []string{}
	}
	if out.Secrets, err = read(ctx, s.Secrets, names, scopes); err != nil {
		return Values{}, err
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

// secretNames is the union of the run's jobs' declared secrets; nil: a job
// declares none, so it may see all.
func secretNames(run store.Run) ([]string, error) {
	wf, ds := spec.Parse(run.Workflow, run.Source)
	if ds.HasErrors() {
		return nil, fmt.Errorf("workflow: %s", ds.Errors())
	}
	seen := map[string]bool{}
	names := []string{}
	for _, j := range run.Jobs {
		job := wf.Job(j.Name)
		if job == nil {
			continue
		}
		if job.Ext.Secrets == nil {
			return nil, nil
		}
		for _, s := range job.Ext.Secrets {
			if !seen[s.Value] {
				seen[s.Value] = true
				names = append(names, s.Value)
			}
		}
	}
	return names, nil
}
