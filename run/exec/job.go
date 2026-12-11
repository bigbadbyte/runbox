package exec

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// DefaultTimeout is GitHub's default timeout-minutes (360).
const DefaultTimeout = 360 * time.Minute

// runJob decides n's if:, expands its matrix and runs its instances.
func (w *walker) runJob(ctx context.Context, n *plan.Node, rep *JobReport) {
	needs, status := w.needsContext(ctx, n)
	env := w.env(n.Job, needs, nil, status)
	run, err := eval.Cond(n.Job.If, env)
	switch {
	case err != nil:
		rep.Result, rep.Err = Failure, fmt.Errorf("if: %w", err)
		return
	case !run && status == "cancelled":
		rep.Result = Cancelled
		return
	case !run:
		rep.Result = Skipped
		return
	}
	if err := w.cfg.Jobs[n.Job.ID].Refuse; err != nil {
		rep.Result, rep.Err = Failure, err
		return
	}
	if ctx.Err() != nil {
		// Only always() / cancelled() jobs get here: they run to their end.
		ctx = context.WithoutCancel(ctx)
	}
	combos, err := plan.Expand(n.Job.Strategy, func(s string) (any, error) { return eval.Text(s, env) })
	if err != nil {
		rep.Result, rep.Err = Failure, fmt.Errorf("strategy.matrix: %w", err)
		return
	}
	rep.Instances = w.runInstances(ctx, n.Job, combos, needs)
	rep.Result = conclude(rep.Instances)
	rep.Outputs = mergeOutputs(rep.Instances)
}

// env builds an expression environment over the run contexts (with j's
// own over them) plus needs and, for an instance, matrix and strategy.
func (w *walker) env(j *spec.Job, needs map[string]any, extra map[string]any, status string) *expr.Env {
	ctx := make(map[string]any, len(w.cfg.Contexts)+len(extra)+1)
	for k, v := range w.cfg.Contexts {
		ctx[k] = v
	}
	for k, v := range w.cfg.Jobs[j.ID].Contexts {
		ctx[k] = v
	}
	ctx["needs"] = needs
	for k, v := range extra {
		ctx[k] = v
	}
	return &expr.Env{Contexts: ctx, Status: status}
}

// strategyOf reads fail-fast (default true) and max-parallel (0: none).
func strategyOf(s *spec.Strategy, env *expr.Env) (failFast bool, maxPar int, err error) {
	failFast = true
	if s == nil {
		return failFast, 0, nil
	}
	if s.FailFast != nil {
		if failFast, err = eval.Bool(*s.FailFast, env); err != nil {
			return false, 0, fmt.Errorf("strategy.fail-fast: %w", err)
		}
	}
	if s.MaxParallel != nil {
		f, err := eval.Number(*s.MaxParallel, env)
		if err != nil {
			return false, 0, fmt.Errorf("strategy.max-parallel: %w", err)
		}
		maxPar = int(f)
	}
	return failFast, maxPar, nil
}

// runInstances runs a job's combinations: at most max-parallel at a time;
// with fail-fast, a failed instance cancels the others.
func (w *walker) runInstances(ctx context.Context, j *spec.Job, combos []plan.Combo, needs map[string]any) []InstanceReport {
	out := make([]InstanceReport, len(combos))
	failFast, maxPar, err := strategyOf(j.Strategy, w.env(j, needs, nil, "success"))
	if err != nil {
		for i, c := range combos {
			out[i] = InstanceReport{Name: instanceName(j, c), Result: Failure, Err: err}
		}
		return out
	}
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	slots := newSlots(maxPar)
	js := jobState{job: j, needs: needs, failFast: failFast, maxPar: maxPar, total: len(combos)}
	var wg sync.WaitGroup
	for i, c := range combos {
		in := w.instance(js, c, i)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out[i] = w.runSlot(jctx, slots, j, in)
			if out[i].Result == Failure && failFast {
				cancel()
			}
		}(i)
	}
	wg.Wait()
	return out
}

// jobState is what every instance of one job shares.
type jobState struct {
	job      *spec.Job
	needs    map[string]any
	failFast bool
	maxPar   int
	total    int
}

func (w *walker) instance(js jobState, c plan.Combo, i int) Instance {
	matrix := make(map[string]any, len(c.Values))
	for k, v := range c.Values {
		matrix[k] = v
	}
	maxPar := js.maxPar
	if maxPar == 0 {
		maxPar = js.total
	}
	strategy := map[string]any{"fail-fast": js.failFast, "job-index": float64(i), "job-total": float64(js.total), "max-parallel": float64(maxPar)}
	env := w.env(js.job, js.needs, map[string]any{"matrix": matrix, "strategy": strategy}, "")
	return Instance{Workflow: w.wf, Job: js.job, Name: instanceName(js.job, c), Index: i, Total: js.total, Contexts: env.Contexts,
		Secrets: w.cfg.Jobs[js.job.ID].Secrets}
}

func instanceName(j *spec.Job, c plan.Combo) string {
	return strings.TrimSpace(j.ID + " " + c.Name())
}

// runSlot waits for a job slot and a run slot, then runs the instance.
func (w *walker) runSlot(ctx context.Context, slots chan struct{}, j *spec.Job, in Instance) InstanceReport {
	rep := InstanceReport{Name: in.Name}
	if !acquire(ctx, slots) {
		rep.Result = Cancelled
		return rep
	}
	defer release(slots)
	if !w.acquire(ctx) {
		rep.Result = Cancelled
		return rep
	}
	defer w.release()
	o := w.attempts(ctx, j, in)
	rep.Result, rep.Outputs, rep.Err = o.Result, o.Outputs, o.Err
	if o.Result == Failure {
		cont, err := continueOnError(j, in)
		if err != nil {
			rep.Err = err
		} else if cont {
			rep.Result = Success
		}
	}
	return rep
}

func continueOnError(j *spec.Job, in Instance) (bool, error) {
	if j.ContinueOnError == nil {
		return false, nil
	}
	b, err := eval.Bool(*j.ContinueOnError, &expr.Env{Contexts: in.Contexts})
	if err != nil {
		return false, fmt.Errorf("continue-on-error: %w", err)
	}
	return b, nil
}

func newSlots(n int) chan struct{} {
	if n <= 0 {
		return nil
	}
	return make(chan struct{}, n)
}

func acquire(ctx context.Context, slots chan struct{}) bool {
	if slots == nil || ctx.Err() != nil {
		return ctx.Err() == nil
	}
	select {
	case slots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func release(slots chan struct{}) {
	if slots != nil {
		<-slots
	}
}
