package cli

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/spec"
)

// multiFlag is a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func pairs(flag string, kvs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, kv := range kvs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%s %q: want name=value", flag, kv)
		}
		out[k] = v
	}
	return out, nil
}

func toAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// inputsOf types -input values by the workflow_dispatch / workflow_call
// declarations and fills defaults; undeclared inputs are an error.
func inputsOf(w *spec.Workflow, given []string) (map[string]any, error) {
	vals, err := pairs("-input", given)
	if err != nil {
		return nil, err
	}
	decl := declaredInputs(w)
	out := map[string]any{}
	for _, name := range sortedNames(vals) {
		in, ok := decl[name]
		if !ok {
			return nil, fmt.Errorf("-input %s: the workflow declares no such input", name)
		}
		v, err := typedInput(in, vals[name])
		if err != nil {
			return nil, fmt.Errorf("-input %s: %w", name, err)
		}
		out[name] = v
	}
	for _, name := range sortedNames(decl) {
		if _, set := out[name]; set {
			continue
		}
		in := decl[name]
		if in.Required && in.Default == nil {
			return nil, fmt.Errorf("-input %s: required", name)
		}
		if in.Default != nil {
			out[name] = in.Default
		}
	}
	return out, nil
}

func declaredInputs(w *spec.Workflow) map[string]*spec.Input {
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

// inputParsers turn a -input value into its declared type (add a type:
// add an entry; types without one stay strings).
var inputParsers = map[string]func(in *spec.Input, v string) (any, error){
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

func typedInput(in *spec.Input, v string) (any, error) {
	if p, ok := inputParsers[in.Type]; ok {
		return p(in, v)
	}
	return v, nil
}

func envMap(environ []string) map[string]string {
	env := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

// githubContext is the github context of a local run.
func githubContext(workdir string, env map[string]string) map[string]any {
	return map[string]any{
		"event_name": "workflow_dispatch", "workspace": workdir, "actor": env["USER"],
		"run_id": "local", "run_number": "1", "run_attempt": "1", "server_url": "", "event": map[string]any{},
	}
}

// printer writes step logs and job results; safe for concurrent jobs.
type printer struct {
	mu    sync.Mutex
	w     io.Writer
	quiet bool
}

func newPrinter(w io.Writer, quiet bool) *printer { return &printer{w: w, quiet: quiet} }

func (p *printer) event(inst string, e agent.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case e.Type == agent.EvStepStart && !p.quiet:
		fmt.Fprintf(p.w, "[%s] ▶ %s\n", inst, e.Name)
	case e.Type == agent.EvLog && !p.quiet:
		fmt.Fprintf(p.w, "[%s]   %s\n", inst, e.Text)
	case e.Type == agent.EvAnnot:
		fmt.Fprintf(p.w, "[%s] %s: %s\n", inst, e.Level, e.Text)
	case e.Type == agent.EvStepEnd && e.Conclusion != agent.Success && !p.quiet:
		fmt.Fprintf(p.w, "[%s] ◀ %s\n", inst, e.Conclusion)
	}
}

func (p *printer) report(r *exec.Report) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, j := range r.Jobs {
		line := fmt.Sprintf("%-10s %s", j.Result, j.ID)
		if j.Err != nil {
			line += ": " + j.Err.Error()
		}
		fmt.Fprintln(p.w, line)
		for _, in := range j.Instances {
			if in.Err != nil {
				fmt.Fprintf(p.w, "  %s: %v\n", in.Name, in.Err)
			}
		}
	}
	fmt.Fprintf(p.w, "workflow: %s\n", r.Result)
}
