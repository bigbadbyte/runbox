// Package exec runs a plan (RFC 004 design 2): it walks the job graph,
// decides each job's `if:` with GitHub's status rules, expands its matrix
// once the jobs it needs are done (their outputs feed the needs context),
// and runs the instances through a Runner with max-parallel, fail-fast,
// continue-on-error, timeout-minutes and retry. It does no I/O itself: the
// Runner (a hub sandbox plus the in-box agent, or a fake) does.
package exec

import (
	"context"
	"sync"

	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

// Instance is one job (one matrix combination) to run.
type Instance struct {
	Workflow *spec.Workflow
	Job      *spec.Job
	Name     string // the job id plus the matrix suffix, e.g. "build (1.24, linux)"
	Index    int    // strategy.job-index
	Attempt  int    // 1-based retry attempt (retry:); 0 or 1: the first
	Total    int    // strategy.job-total
	// Contexts are what its expressions see: github, inputs, vars, needs,
	// matrix and strategy (JSON-shaped).
	Contexts map[string]any
	// Secrets are what the job may see (nil: the runner's own); a job's
	// Config.Jobs entry sets them.
	Secrets map[string]string
}

// SecretsOr is in's secrets, or def if it has none of its own.
func (in Instance) SecretsOr(def map[string]string) map[string]string {
	if in.Secrets != nil {
		return in.Secrets
	}
	return def
}

// JobValues are what one job sees instead of the run's: contexts that
// replace the run-wide ones (e.g. vars) and its secrets (nil: the
// runner's own). An environment's scoped values arrive this way. Refuse
// fails the job (once its if: lets it run) without running it.
type JobValues struct {
	Contexts map[string]any
	Secrets  map[string]string
	Refuse   error
}

// Outcome is how an instance ended.
type Outcome struct {
	Result   Result // Success, Failure or Cancelled
	ExitCode int    // the failing step's exit code (retry.on)
	Outputs  map[string]string
	Err      error
}

// Runner runs one job instance to its end. It must honour ctx: when ctx
// is done it stops the instance and reports Cancelled.
type Runner interface {
	RunJob(ctx context.Context, in Instance) Outcome
}

// RunnerFunc adapts a function to Runner.
type RunnerFunc func(ctx context.Context, in Instance) Outcome

// RunJob implements Runner.
func (f RunnerFunc) RunJob(ctx context.Context, in Instance) Outcome { return f(ctx, in) }

// Config is what Run needs besides the plan.
type Config struct {
	Runner Runner
	// Contexts are the run-wide contexts (github, inputs, vars).
	Contexts map[string]any
	// Jobs are per-job values by job id (none: the run's).
	Jobs map[string]JobValues
	// MaxParallel caps running instances over the whole run (0: no cap; the
	// hub's admission still applies).
	MaxParallel int
	// Sleep waits between retries (nil: a timer honouring ctx).
	Sleep func(ctx context.Context, d Duration) error
}

// Run runs every job of p and reports. Cancelling ctx cancels the run:
// running instances get a cancelled context, jobs not started are
// cancelled unless their if: says always().
func Run(ctx context.Context, p *plan.Plan, cfg Config) *Report {
	w := &walker{cfg: cfg, wf: p.Workflow, done: map[*plan.Node]chan struct{}{}, reports: map[*plan.Node]*JobReport{}}
	if cfg.MaxParallel > 0 {
		w.slots = make(chan struct{}, cfg.MaxParallel)
	}
	if w.cfg.Sleep == nil {
		w.cfg.Sleep = eval.Sleep
	}
	for _, n := range p.Nodes {
		w.done[n] = make(chan struct{})
		w.reports[n] = &JobReport{ID: n.ID()}
	}
	var wg sync.WaitGroup
	for _, n := range p.Nodes {
		wg.Add(1)
		go func(n *plan.Node) {
			defer wg.Done()
			defer close(w.done[n])
			for _, d := range n.Needs {
				<-w.done[d]
			}
			w.runJob(ctx, n, w.reports[n])
		}(n)
	}
	wg.Wait()
	rep := &Report{}
	for _, n := range p.Nodes {
		rep.Jobs = append(rep.Jobs, w.reports[n])
	}
	rep.Result = overall(rep.Jobs)
	return rep
}

// walker is one Run's state. A job's report is written only by its own
// goroutine and read by dependents after its done channel is closed.
type walker struct {
	cfg     Config
	wf      *spec.Workflow
	slots   chan struct{}
	done    map[*plan.Node]chan struct{}
	reports map[*plan.Node]*JobReport
}

// needsContext is needs.<id>.{result, outputs} of n's direct needs, and
// the status the job's if: sees: success only if every need succeeded.
func (w *walker) needsContext(ctx context.Context, n *plan.Node) (map[string]any, string) {
	needs := map[string]any{}
	status := "success"
	for _, d := range n.Needs {
		r := w.reports[d]
		outs := map[string]any{}
		for k, v := range r.Outputs {
			outs[k] = v
		}
		needs[d.ID()] = map[string]any{"result": string(r.Result), "outputs": outs}
		switch {
		case r.Result == Failure || r.Result == Cancelled:
			status = "failure"
		case r.Result == Skipped && status == "success":
			status = "skipped" // neither success() nor failure()
		}
	}
	if ctx.Err() != nil {
		status = "cancelled"
	}
	return needs, status
}

func (w *walker) acquire(ctx context.Context) bool {
	if w.slots == nil {
		return true
	}
	select {
	case w.slots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (w *walker) release() {
	if w.slots != nil {
		<-w.slots
	}
}
