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
// docker:// steps are not run yet.
var stepKinds = map[string]stepKindRunner{
	"run": runScript,
}

func init() {
	stepKinds["action"], stepKinds["local"] = runAction, runAction
}

// stepRun is one step being run.
type stepRun struct {
	j         *jobRun
	f         *frame
	index     int
	step      *spec.Step
	env       map[string]string // the step's evaluated env:
	files     map[string]string // file command variable -> path
	masker    *Masker
	stopToken string
	try       int               // the current retry attempt
	phase     string            // PhasePre / PhasePost: an action's hook
	act       *action           // the action being run (its state)
	extra     map[string]string // the action's env (INPUT_*, ...)
}

func (r *stepRun) send(e Event) {
	if r.f.outer != nil {
		r.f.outer.send(e) // a composite's step reports on the action's step
		return
	}
	e.Step, e.Phase = r.index, r.phase
	if r.try > 1 {
		e.Attempt = r.try
	}
	r.j.send(e)
}

func (r *stepRun) log(stream, text string) {
	r.send(Event{Type: EvLog, Stream: stream, Text: r.masker.Apply(text)})
}

func (r *stepRun) fail(format string, a ...any) {
	r.send(Event{Type: EvAnnot, Level: "error", Text: r.masker.Apply(fmt.Sprintf(format, a...))})
}

// step runs step i: decide its if:, run its attempts, record the result.
func (f *frame) step(ctx context.Context, i int, s *spec.Step) {
	j := f.j
	r := &stepRun{j: j, f: f, index: i, step: s, masker: j.masker}
	status := f.status
	if ctx.Err() != nil {
		status = Cancelled
	}
	if name := j.masker.Apply(f.stepName(s)); f.outer == nil {
		r.send(Event{Type: EvStepStart, Name: name})
	} else {
		r.log("stdout", "▶ "+name)
	}
	run, err := eval.Cond(s.If, f.exprEnv(nil, status))
	if err != nil {
		r.fail("if: %v", err)
		f.record(r, Failure, Failure, 0)
		return
	}
	if !run {
		f.record(r, Skipped, Skipped, 0)
		return
	}
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx) // an always() / cancelled() step
	}
	outcome, code := r.attempts(ctx)
	conclusion := outcome
	if outcome == Failure {
		cont, err := eval.OptBool(s.ContinueOnError, f.exprEnv(r.env, status), false)
		if err != nil {
			r.fail("continue-on-error: %v", err)
		} else if cont {
			conclusion = Success
		}
	}
	f.record(r, outcome, conclusion, code)
}

// stepName is name:, else "Run <first line>", else uses.
func (f *frame) stepName(s *spec.Step) string {
	if s.Name.Value != "" || s.Name.Expr != nil {
		if n, err := eval.String(s.Name, f.exprEnv(nil, f.status)); err == nil {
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

// record sends step-end (a composite's steps: none), fills steps.<id>
// and updates the frame's status.
func (f *frame) record(r *stepRun, outcome, conclusion string, code int) {
	if f.outer == nil {
		r.send(Event{Type: EvStepEnd, Outcome: outcome, Conclusion: conclusion, ExitCode: code})
	}
	if conclusion == Failure && f.status != Failure {
		f.status, f.exitCode = Failure, code
	}
	if id := r.step.ID.Value; id != "" {
		st := f.stepState(id)
		st["outcome"], st["conclusion"] = outcome, conclusion
	}
}

// attempts runs the step under its timeout, retrying as retry: says.
func (r *stepRun) attempts(ctx context.Context) (string, int) {
	env := r.f.exprEnv(nil, r.f.status)
	vals, err := eval.Map(r.step.Env, env)
	if err != nil {
		r.fail("env: %v", err)
		return Failure, 0
	}
	r.env = vals
	env = r.f.exprEnv(vals, r.f.status)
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
	return r.conclude(ctx, code, err), code
}

// conclude is how a run ended: its outcome (a failure is annotated).
func (r *stepRun) conclude(ctx context.Context, code int, err error) string {
	switch {
	case errors.Is(context.Cause(ctx), ErrStepTimeout):
		r.fail("the step ran past timeout-minutes")
		return Failure
	case ctx.Err() != nil:
		return Cancelled
	case err != nil:
		r.fail("%v", err)
		return Failure
	case code != 0:
		r.fail("process exited with code %d", code)
		return Failure
	}
	return Success
}

// exprEnv is the step's expression environment.
func (r *stepRun) exprEnv() *expr.Env { return r.f.exprEnv(r.env, r.f.status) }
