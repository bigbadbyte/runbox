package exec

import (
	"fmt"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// template is an if:'s parsed condition (nil: none).
func template(s *spec.String) *expr.Template {
	if s == nil || s.Expr == nil {
		return nil
	}
	return s.Expr
}

// evalString evaluates text with ${{ }} (plain text stays text).
func evalString(s string, env *expr.Env) (any, error) {
	t, err := expr.ParseTemplate(s)
	if err != nil {
		return nil, err
	}
	return expr.EvalTemplate(t, env)
}

func boolOf(b spec.Bool, env *expr.Env) (bool, error) {
	if b.Expr == nil {
		return b.Value, nil
	}
	v, err := expr.EvalTemplate(b.Expr, env)
	if err != nil {
		return false, err
	}
	return expr.Truthy(v), nil
}

func numberOf(n spec.Number, env *expr.Env) (float64, error) {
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
