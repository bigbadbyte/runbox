package exec

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// Duration is a time.Duration (kept as its own name for Config.Sleep).
type Duration = time.Duration

// ErrTimeout: the job ran past timeout-minutes.
var ErrTimeout = errors.New("exec: job timed out")

// retryPolicy is a job's runbox retry: extension.
type retryPolicy struct {
	attempts int
	backoff  time.Duration
	on       []int
}

func retryOf(r *spec.Retry, env *expr.Env) (retryPolicy, error) {
	p := retryPolicy{attempts: 1}
	if r == nil {
		return p, nil
	}
	if r.Attempts != nil {
		n, err := numberOf(*r.Attempts, env)
		if err != nil {
			return p, fmt.Errorf("retry.attempts: %w", err)
		}
		p.attempts = max(int(n), 1)
	}
	if r.Backoff.Value != "" {
		d, err := time.ParseDuration(r.Backoff.Value)
		if err != nil {
			return p, fmt.Errorf("retry.backoff: %w", err)
		}
		p.backoff = d
	}
	p.on = r.On
	return p, nil
}

// retries: a failure (not a cancellation) whose exit code is listed (or
// any, without a list).
func (p retryPolicy) retries(o Outcome) bool {
	if o.Result != Failure {
		return false
	}
	if len(p.on) == 0 {
		return true
	}
	for _, c := range p.on {
		if c == o.ExitCode {
			return true
		}
	}
	return false
}

// attempts runs the instance under its timeout, retrying as the job's
// retry: says.
func (w *walker) attempts(ctx context.Context, j *spec.Job, in Instance) Outcome {
	env := &expr.Env{Contexts: in.Contexts}
	pol, err := retryOf(j.Ext.Retry, env)
	if err != nil {
		return Outcome{Result: Failure, Err: err}
	}
	timeout, err := timeoutOf(j.TimeoutMinutes, env)
	if err != nil {
		return Outcome{Result: Failure, Err: err}
	}
	var o Outcome
	for a := 1; a <= pol.attempts; a++ {
		if a > 1 {
			if err := w.cfg.Sleep(ctx, pol.backoff); err != nil {
				return Outcome{Result: Cancelled, Err: err}
			}
		}
		o = runTimed(ctx, w.cfg.Runner, in, timeout)
		if !pol.retries(o) {
			break
		}
	}
	return o
}

func timeoutOf(n *spec.Number, env *expr.Env) (time.Duration, error) {
	if n == nil {
		return DefaultTimeout, nil
	}
	f, err := numberOf(*n, env)
	if err != nil {
		return 0, fmt.Errorf("timeout-minutes: %w", err)
	}
	if f <= 0 {
		return 0, fmt.Errorf("timeout-minutes: %v is not positive", f)
	}
	return time.Duration(f * float64(time.Minute)), nil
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

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
