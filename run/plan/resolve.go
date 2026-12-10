package plan

import (
	"fmt"
	"sort"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// resolve evaluates a matrix's expressions: the whole matrix, from:, a
// dimension, include/exclude, or strings inside literal values.
func resolve(sm *spec.Matrix, eval Eval) (*matrix, error) {
	if sm.Expr != nil {
		v, err := eval(sm.Expr.Value)
		if err != nil {
			return nil, err
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: the matrix expression gave %s, want an object", ErrBadMatrix, kind(v))
		}
		return fromObject(obj, eval)
	}
	obj := map[string]any{}
	for k, v := range sm.Dims {
		obj[k] = v
	}
	if sm.Include != nil {
		obj["include"] = unwrap(sm.Include)
	}
	if sm.Exclude != nil {
		obj["exclude"] = unwrap(sm.Exclude)
	}
	m, err := fromObject(obj, eval, append(sm.Keys, "include", "exclude")...)
	if err != nil || sm.From == nil {
		return m, err
	}
	v, err := eval(sm.From.Value)
	if err != nil {
		return nil, err
	}
	if m.from, err = objects(v, "from"); err != nil {
		return nil, err
	}
	return m, nil
}

// fromObject reads a matrix object; order is the dimension order (else sorted).
func fromObject(obj map[string]any, eval Eval, order ...string) (*matrix, error) {
	m := &matrix{dims: map[string][]any{}}
	if len(order) == 0 {
		order = sortedKeys(obj)
	}
	for _, k := range order {
		raw, ok := obj[k]
		if !ok {
			continue
		}
		v, err := deepEval(raw, eval)
		if err != nil {
			return nil, err
		}
		switch k {
		case "include", "exclude":
			list, err := objects(v, k)
			if err != nil {
				return nil, err
			}
			if k == "include" {
				m.include = list
			} else {
				m.exclude = list
			}
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("%w: dimension %q is %s, want a list", ErrBadMatrix, k, kind(v))
		}
		m.keys = append(m.keys, k)
		m.dims[k] = list
	}
	return m, nil
}

// deepEval evaluates every string with ${{ }} inside a JSON-shaped value;
// a string that is one whole expression keeps the expression's type.
func deepEval(v any, eval Eval) (any, error) {
	switch x := v.(type) {
	case string:
		t, err := expr.ParseTemplate(x)
		if err != nil || !t.HasExpr() {
			return x, err
		}
		return eval(x)
	case []any:
		out := make([]any, len(x))
		for i, it := range x {
			var err error
			if out[i], err = deepEval(it, eval); err != nil {
				return nil, err
			}
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, it := range x {
			var err error
			if out[k], err = deepEval(it, eval); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return v, nil
}

func objects(v any, what string) ([]map[string]any, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s is %s, want a list of objects", ErrBadMatrix, what, kind(v))
	}
	out := make([]map[string]any, 0, len(list))
	for _, it := range list {
		o, ok := it.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: %s has %s, want objects", ErrBadMatrix, what, kind(it))
		}
		out = append(out, o)
	}
	return out, nil
}

func kind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "an object"
	case []any:
		return "a list"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	}
	return "a number"
}

func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// unwrap: spec keeps `include: ${{ x }}` as a one-item list of the string.
func unwrap(list []any) any {
	if len(list) == 1 {
		if s, ok := list[0].(string); ok {
			return s
		}
	}
	return list
}
