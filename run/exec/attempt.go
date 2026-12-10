package exec

import (
	"context"
	"errors"
	"time"

	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// Duration is a time.Duration (kept as its own name for Config.Sleep).
type Duration = time.Duration

// ErrTimeout: the job ran past timeout-minutes.
var ErrTimeout = errors.New("exec: job timed out")

// attempts runs the instance under its timeout, retrying as the job's
// retry: says.
func (w *walker) attempts(ctx context.Context, j *spec.Job, in Instance) Outcome {
	env := &expr.Env{Contexts: in.Contexts}
	pol, err := eval.RetryOf(j.Ext.Retry, env)
	if err != nil {
		return Outcome{Result: Failure, Err: err}
	}
	timeout, err := eval.Timeout(j.TimeoutMinutes, env, DefaultTimeout)
	if err != nil {
		return Outcome{Result: Failure, Err: err}
	}
	var o Outcome
	for a := 1; a <= pol.Attempts; a++ {
		if a > 1 {
			if err := w.cfg.Sleep(ctx, pol.Backoff); err != nil {
				return Outcome{Result: Cancelled, Err: err}
			}
		}
		in.Attempt = a
		o = runTimed(ctx, w.cfg.Runner, in, timeout)
		if o.Result != Failure || !pol.Retries(o.ExitCode) {
			break
		}
	}
	return o
}

// runTimed runs one attempt; running past the timeout is a failure.
func runTimed(ctx context.Context, r Runner, in Instance, d time.Duration) Outcome {
	tctx, cancel := context.WithTimeoutCause(ctx, d, ErrTimeout)
	defer cancel()
	o := r.RunJob(tctx, in)
	if o.Result != Success && ctx.Err() == nil && errors.Is(context.Cause(tctx), ErrTimeout) {
		return Outcome{Result: Failure, ExitCode: o.ExitCode, Outputs: o.Outputs, Err: ErrTimeout}
	}
	return o
}
