// Package eval turns spec values (scalars that may hold ${{ }}) into Go
// values at run time, and reads the run-time policies the executor and the
// agent share: timeout-minutes and the runbox retry.
package eval

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// Cond evaluates an if: (nil: success()) with GitHub's status rules.
func Cond(s *spec.String, env *expr.Env) (bool, error) {
	if s == nil || s.Expr == nil {
		return expr.Condition(nil, env)
	}
	return expr.Condition(s.Expr, env)
}

// Text evaluates text with ${{ }} (plain text stays text); a lone
// expression keeps its type.
func Text(s string, env *expr.Env) (any, error) {
	t, err := expr.ParseTemplate(s)
	if err != nil {
		return nil, err
	}
	return expr.EvalTemplate(t, env)
}

// String evaluates a spec string to text.
func String(s spec.String, env *expr.Env) (string, error) {
	if s.Expr == nil {
		return s.Value, nil
	}
	v, err := expr.EvalTemplate(s.Expr, env)
	if err != nil {
		return "", err
	}
	return expr.ToString(v), nil
}

// Map evaluates every value of m (keys in order, so errors are stable).
func Map(m map[string]spec.String, env *expr.Env) (map[string]string, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(m))
	for _, k := range keys {
		v, err := String(m[k], env)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

// Bool evaluates a spec bool (an expression: its truthiness).
func Bool(b spec.Bool, env *expr.Env) (bool, error) {
	if b.Expr == nil {
		return b.Value, nil
	}
	v, err := expr.EvalTemplate(b.Expr, env)
	if err != nil {
		return false, err
	}
	return expr.Truthy(v), nil
}

// OptBool is Bool for an optional key (nil: def).
func OptBool(b *spec.Bool, env *expr.Env, def bool) (bool, error) {
	if b == nil {
		return def, nil
	}
	return Bool(*b, env)
}

// Number evaluates a spec number; a non-number is an error.
func Number(n spec.Number, env *expr.Env) (float64, error) {
	if n.Expr == nil {
		return n.Value, nil
	}
	v, err := expr.EvalTemplate(n.Expr, env)
	if err != nil {
		return 0, err
	}
	f := expr.ToNumber(v)
	if f != f { // NaN
		return 0, fmt.Errorf("%q is not a number", expr.ToString(v))
	}
	return f, nil
}

// Timeout reads timeout-minutes (nil: def). It must be positive.
func Timeout(n *spec.Number, env *expr.Env, def time.Duration) (time.Duration, error) {
	if n == nil {
		return def, nil
	}
	f, err := Number(*n, env)
	if err != nil {
		return 0, fmt.Errorf("timeout-minutes: %w", err)
	}
	if f <= 0 {
		return 0, fmt.Errorf("timeout-minutes: %v is not positive", f)
	}
	return time.Duration(f * float64(time.Minute)), nil
}

// Retry is a runbox retry: policy.
type Retry struct {
	Attempts int // at least 1
	Backoff  time.Duration
	On       []int // exit codes; empty: any
}

// RetryOf reads a retry: (nil: one attempt).
func RetryOf(r *spec.Retry, env *expr.Env) (Retry, error) {
	p := Retry{Attempts: 1}
	if r == nil {
		return p, nil
	}
	if r.Attempts != nil {
		n, err := Number(*r.Attempts, env)
		if err != nil {
			return p, fmt.Errorf("retry.attempts: %w", err)
		}
		p.Attempts = max(int(n), 1)
	}
	if r.Backoff.Value != "" {
		d, err := time.ParseDuration(r.Backoff.Value)
		if err != nil {
			return p, fmt.Errorf("retry.backoff: %w", err)
		}
		p.Backoff = d
	}
	p.On = r.On
	return p, nil
}

// Retries reports whether a failure with this exit code is retried.
func (p Retry) Retries(exitCode int) bool {
	if len(p.On) == 0 {
		return true
	}
	for _, c := range p.On {
		if c == exitCode {
			return true
		}
	}
	return false
}

// Sleep waits d or until ctx ends (its error then).
func Sleep(ctx context.Context, d time.Duration) error {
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
