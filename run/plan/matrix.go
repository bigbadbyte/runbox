package plan

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// MaxCombos is GitHub's limit of matrix combinations per job.
const MaxCombos = 256

// Combo is one matrix combination; Keys keeps the order for display.
type Combo struct {
	Keys   []string
	Values map[string]any
}

// Name is GitHub's display suffix: "(v1, v2)", or "" without a matrix.
func (c Combo) Name() string {
	if len(c.Keys) == 0 {
		return ""
	}
	parts := make([]string, len(c.Keys))
	for i, k := range c.Keys {
		parts[i] = display(c.Values[k])
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func display(v any) string {
	switch v.(type) {
	case map[string]any, []any:
		b, _ := json.Marshal(v)
		return string(b)
	}
	return expr.ToString(v)
}

// Eval evaluates a template string (text with ${{ }}) in the job's
// strategy scope (github, inputs, vars, needs).
type Eval func(template string) (any, error)

// Errors of Expand.
var (
	ErrEmptyMatrix = errors.New("plan: the matrix has no combinations")
	ErrTooMany     = fmt.Errorf("plan: more than %d matrix combinations", MaxCombos)
	ErrBadMatrix   = errors.New("plan: bad matrix")
)

// Expand returns the combinations of a job's matrix; a job without one has
// a single empty combination.
func Expand(s *spec.Strategy, eval Eval) ([]Combo, error) {
	if s == nil || s.Matrix == nil {
		return []Combo{{Values: map[string]any{}}}, nil
	}
	m, err := resolve(s.Matrix, eval)
	if err != nil {
		return nil, err
	}
	combos := m.product()
	if len(combos) > MaxCombos {
		return nil, ErrTooMany
	}
	combos = exclude(combos, m.exclude)
	combos = include(combos, m.include, m.keys)
	switch {
	case len(combos) == 0:
		return nil, ErrEmptyMatrix
	case len(combos) > MaxCombos:
		return nil, ErrTooMany
	}
	return combos, nil
}

// matrix is a spec.Matrix with every expression evaluated.
type matrix struct {
	keys             []string
	dims             map[string][]any
	from             []map[string]any
	include, exclude []map[string]any
}

func (m *matrix) product() []Combo {
	if m.from != nil {
		out := make([]Combo, 0, len(m.from))
		for _, v := range m.from {
			out = append(out, comboOf(v, m.keys))
		}
		return out
	}
	if len(m.keys) == 0 {
		return nil
	}
	out := []Combo{{Values: map[string]any{}}}
	for _, k := range m.keys {
		var next []Combo
		for _, c := range out {
			for _, v := range m.dims[k] {
				next = append(next, c.with(k, v))
			}
		}
		out = next
		if len(out) > MaxCombos {
			return out
		}
	}
	return out
}

func (c Combo) with(k string, v any) Combo {
	vals := make(map[string]any, len(c.Values)+1)
	for kk, vv := range c.Values {
		vals[kk] = vv
	}
	keys := c.Keys
	if _, had := vals[k]; !had {
		keys = append(append([]string(nil), c.Keys...), k)
	}
	vals[k] = v
	return Combo{Keys: keys, Values: vals}
}

// comboOf builds a combination from an object; known keys first in their
// order, the rest sorted.
func comboOf(v map[string]any, order []string) Combo {
	c := Combo{Values: map[string]any{}}
	for _, k := range order {
		if x, ok := v[k]; ok {
			c = c.with(k, x)
		}
	}
	for _, k := range sortedKeys(v) {
		c = c.with(k, v[k])
	}
	return c
}

// exclude drops the combinations that match an entry on all its keys.
func exclude(combos []Combo, rules []map[string]any) []Combo {
	out := combos[:0:0]
	for _, c := range combos {
		if !matchesAny(c, rules) {
			out = append(out, c)
		}
	}
	return out
}

func matchesAny(c Combo, rules []map[string]any) bool {
	for _, r := range rules {
		if matches(c, r, nil) {
			return true
		}
	}
	return false
}

// matches: every key of r (only original dimensions when dims is set) has
// the same value in c.
func matches(c Combo, r map[string]any, dims map[string]bool) bool {
	for k, v := range r {
		if dims != nil && !dims[k] {
			continue
		}
		if x, ok := c.Values[k]; !ok || !reflect.DeepEqual(x, v) {
			return false
		}
	}
	return true
}

// include follows GitHub: an entry extends every combination whose original
// dimension values it does not overwrite; an entry that extends none is a
// new combination.
func include(combos []Combo, rules []map[string]any, keys []string) []Combo {
	dims := map[string]bool{}
	for _, k := range keys {
		dims[k] = true
	}
	n := len(combos) // only the product's combinations are extended
	for _, r := range rules {
		added := false
		for i, c := range combos[:n] {
			if !matches(c, r, dims) {
				continue
			}
			for _, k := range sortedKeys(r) {
				if !dims[k] {
					combos[i] = combos[i].with(k, r[k])
				}
			}
			added = true
		}
		if !added {
			combos = append(combos, comboOf(r, keys))
		}
	}
	return combos
}
