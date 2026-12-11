package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/inputs"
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

// inputsOf types -input values (spec/inputs).
func inputsOf(w *spec.Workflow, given []string) (map[string]any, error) {
	vals, err := pairs("-input", given)
	if err != nil {
		return nil, err
	}
	out, err := inputs.Resolve(w, vals)
	if err != nil {
		return nil, fmt.Errorf("-%w", err)
	}
	return out, nil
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
func githubContext(workdir, runID string, env map[string]string) map[string]any {
	return map[string]any{
		"event_name": "workflow_dispatch", "workspace": workdir, "actor": env["USER"],
		"run_id": runID, "run_number": "1", "run_attempt": "1", "server_url": "", "event": map[string]any{},
	}
}
