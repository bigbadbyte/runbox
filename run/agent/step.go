package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// ErrStepTimeout: a step ran past its timeout-minutes.
var ErrStepTimeout = errors.New("agent: step timed out")

// stepKindRunner runs one attempt of a step of its kind: the exit code,
// or an error when it could not run at all.
type stepKindRunner func(ctx context.Context, r *stepRun) (int, error)

// stepKinds maps spec step kinds to runners (add a kind: add an entry).
// docker://, ./local and actions are RFC 006.
var stepKinds = map[string]stepKindRunner{
	"run": runScript,
}

// stepRun is one step being run.
type stepRun struct {
	j         *jobRun
	index     int
	step      *spec.Step
	env       map[string]string // the step's evaluated env:
	files     map[string]string // file command variable -> path
	masker    *Masker
	stopToken string
	try       int // the current retry attempt
}

func (r *stepRun) send(e Event) {
	e.Step = r.index
	if r.try > 1 {
		e.Attempt = r.try
	}
	r.j.send(e)
}

func (r *stepRun) log(stream, text string) {
	r.send(Event{Type: EvLog, Stream: stream, Text: r.masker.Apply(text)})
}

func (r *stepRun) fail(format string, a ...any) {
	r.j.annotate(r.index, "error", fmt.Sprintf(format, a...))
}

// step runs step i: decide its if:, run its attempts, record the result.
func (j *jobRun) step(ctx context.Context, i int, s *spec.Step) {
	r := &stepRun{j: j, index: i, step: s, masker: j.masker}
	status := j.status
	if ctx.Err() != nil {
		status = Cancelled
	}
	r.send(Event{Type: EvStepStart, Name: j.masker.Apply(j.stepName(s))})
	run, err := eval.Cond(s.If, j.exprEnv(nil, status))
	if err != nil {
		r.fail("if: %v", err)
		j.record(r, Failure, Failure, 0)
		return
	}
	if !run {
		j.record(r, Skipped, Skipped, 0)
		return
	}
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx) // an always() / cancelled() step
	}
	outcome, code := r.attempts(ctx)
	conclusion := outcome
	if outcome == Failure {
		cont, err := eval.OptBool(s.ContinueOnError, j.exprEnv(r.env, status), false)
		if err != nil {
			r.fail("continue-on-error: %v", err)
		} else if cont {
			conclusion = Success
		}
	}
	j.record(r, outcome, conclusion, code)
}

// stepName is name:, else "Run <first line>", else uses.
func (j *jobRun) stepName(s *spec.Step) string {
	if s.Name.Value != "" || s.Name.Expr != nil {
		if n, err := eval.String(s.Name, j.exprEnv(nil, j.status)); err == nil {
			return n
		}
		return s.Name.Value
	}
	if s.Run != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(s.Run.Value), "\n")
		return "Run " + line
	}
	if s.Uses != nil {
		return "Run " + s.Uses.Value
	}
	return "step"
}

// record sends step-end, fills steps.<id> and updates the job status.
func (j *jobRun) record(r *stepRun, outcome, conclusion string, code int) {
	r.send(Event{Type: EvStepEnd, Outcome: outcome, Conclusion: conclusion, ExitCode: code})
	if conclusion == Failure && j.status != Failure {
		j.status, j.exitCode = Failure, code
	}
	if id := r.step.ID.Value; id != "" {
		if _, ok := j.steps[id].(map[string]any); !ok {
			j.steps[id] = map[string]any{"outputs": map[string]any{}}
		}
		st := j.steps[id].(map[string]any)
		st["outcome"], st["conclusion"] = outcome, conclusion
	}
}

// attempts runs the step under its timeout, retrying as retry: says.
func (r *stepRun) attempts(ctx context.Context) (string, int) {
	env := r.j.exprEnv(nil, r.j.status)
	vals, err := eval.Map(r.step.Env, env)
	if err != nil {
		r.fail("env: %v", err)
		return Failure, 0
	}
	r.env = vals
	env = r.j.exprEnv(vals, r.j.status)
	pol, err := eval.RetryOf(r.step.Retry, env)
	if err != nil {
		r.fail("%v", err)
		return Failure, 0
	}
	timeout, err := eval.Timeout(r.step.TimeoutMinutes, env, 0)
	if err != nil {
		r.fail("%v", err)
		return Failure, 0
	}
	var outcome string
	var code int
	for a := 1; a <= pol.Attempts; a++ {
		r.try = a
		if a > 1 {
			r.log("stdout", fmt.Sprintf("retry: attempt %d of %d", a, pol.Attempts))
			if err := r.j.cfg.Sleep(ctx, pol.Backoff); err != nil {
				return Cancelled, code
			}
		}
		outcome, code = r.attempt(ctx, timeout)
		if outcome != Failure || !pol.Retries(code) {
			break
		}
	}
	return outcome, code
}

// attempt runs once, with a timeout when one is set (0: the job's).
func (r *stepRun) attempt(ctx context.Context, timeout time.Duration) (string, int) {
	run, ok := stepKinds[r.step.Kind]
	if !ok {
		r.fail("steps of kind %q are not run by runbox yet", r.step.Kind)
		return Failure, 0
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, timeout, ErrStepTimeout)
		defer cancel()
	}
	code, err := run(ctx, r)
	switch {
	case errors.Is(context.Cause(ctx), ErrStepTimeout):
		r.fail("the step ran past timeout-minutes")
		return Failure, code
	case ctx.Err() != nil:
		return Cancelled, code
	case err != nil:
		r.fail("%v", err)
		return Failure, code
	case code != 0:
		r.fail("process exited with code %d", code)
		return Failure, code
	}
	return Success, 0
}

// exprEnv is the step's expression environment.
func (r *stepRun) exprEnv() *expr.Env { return r.j.exprEnv(r.env, r.j.status) }
