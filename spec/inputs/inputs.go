// Package inputs types the inputs given to a run (`runbox run -input`, the
// API's submit) by the workflow's workflow_dispatch / workflow_call
// declarations, as GitHub does: values come as text, are parsed by the
// declared type and defaults fill the rest.
package inputs

import (
	"fmt"
	"sort"
	"strconv"

	"github.com/bigbadbyte/runbox/spec"
)

// Resolve types given and fills defaults; undeclared and missing required
// inputs are errors ("input <name>: …").
func Resolve(w *spec.Workflow, given map[string]string) (map[string]any, error) {
	decl := Declared(w)
	out := map[string]any{}
	for _, name := range sorted(given) {
		in, ok := decl[name]
		if !ok {
			return nil, fmt.Errorf("input %s: the workflow declares no such input", name)
		}
		v, err := Typed(in, given[name])
		if err != nil {
			return nil, fmt.Errorf("input %s: %w", name, err)
		}
		out[name] = v
	}
	for _, name := range sorted(decl) {
		if _, set := out[name]; set {
			continue
		}
		in := decl[name]
		if in.Required && in.Default == nil {
			return nil, fmt.Errorf("input %s: required", name)
		}
		if in.Default != nil {
			out[name] = in.Default
		}
	}
	return out, nil
}

// Declared are the inputs of the workflow's dispatch and call triggers.
func Declared(w *spec.Workflow) map[string]*spec.Input {
	out := map[string]*spec.Input{}
	for _, t := range w.On {
		var ins []*spec.Input
		switch c := t.Config.(type) {
		case *spec.Dispatch:
			ins = c.Inputs
		case *spec.Call:
			ins = c.Inputs
		}
		for _, in := range ins {
			out[in.Name] = in
		}
	}
	return out
}

// Parsers turn a value into its declared type (add a type: add an entry;
// types without one stay strings).
var Parsers = map[string]func(in *spec.Input, v string) (any, error){
	"number": func(_ *spec.Input, v string) (any, error) {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", v)
		}
		return f, nil
	},
	"boolean": func(_ *spec.Input, v string) (any, error) {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("%q is not true or false", v)
		}
		return b, nil
	},
	"choice": func(in *spec.Input, v string) (any, error) {
		for _, o := range in.Options {
			if o.Value == v {
				return v, nil
			}
		}
		return nil, fmt.Errorf("%q is not one of the options", v)
	},
}

// Typed parses v by in's type.
func Typed(in *spec.Input, v string) (any, error) {
	if p, ok := Parsers[in.Type]; ok {
		return p(in, v)
	}
	return v, nil
}

func sorted[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
