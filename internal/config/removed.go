package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Removed keys (0.11.0, rfc GHA-011): the per-runner limits moved under
// runner.resources.max. They are rejected everywhere (YAML, flags, env)
// with the replacement named, instead of the generic "unknown key".
var removedRunnerKeys = map[string]string{
	"cpus":        "runner.resources.max.cpus",
	"memoryMB":    "runner.resources.max.memoryMB",
	"pidsLimit":   "runner.resources.max.pids",
	"diskMB":      "runner.resources.max.diskMB",
	"ioReadMBps":  "runner.resources.max.ioReadMBps",
	"ioWriteMBps": "runner.resources.max.ioWriteMBps",
	"ioWeight":    "runner.resources.min.cpus (io.weight now follows the CPU guarantee)",
}

// checkRemovedYAML rejects removed keys under runner: (root and aux profiles).
func checkRemovedYAML(b []byte, path string) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil || len(doc.Content) == 0 {
		return nil // the real decoder reports it
	}
	var errs []string
	var walk func(m *yaml.Node, where string)
	walk = func(m *yaml.Node, where string) {
		if m.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			k, v := m.Content[i].Value, m.Content[i+1]
			switch k {
			case "runner":
				if v.Kind != yaml.MappingNode {
					continue
				}
				for j := 0; j+1 < len(v.Content); j += 2 {
					if _, gone := removedRunnerKeys[v.Content[j].Value]; gone {
						errs = append(errs, fmt.Sprintf("line %d: %srunner.%s was removed in 0.11.0, use %s%s",
							v.Content[j].Line, where, v.Content[j].Value, where, removedRunnerKeys[v.Content[j].Value]))
					}
				}
			case "aux":
				if v.Kind == yaml.MappingNode {
					for j := 0; j+1 < len(v.Content); j += 2 {
						walk(v.Content[j+1], "aux."+v.Content[j].Value+".")
					}
				}
			}
		}
	}
	walk(doc.Content[0], "")
	if len(errs) > 0 {
		return fmt.Errorf("%s:\n  %s", path, strings.Join(errs, "\n  "))
	}
	return nil
}

// checkRemovedArgs rejects --runner.<old> and --aux.<p>.runner.<old>.
func checkRemovedArgs(args []string) error {
	for _, a := range args {
		if a == "--" {
			break
		}
		name := strings.TrimLeft(a, "-")
		if name == a {
			continue
		}
		name, _, _ = strings.Cut(name, "=")
		where := ""
		if strings.HasPrefix(name, "aux.") {
			p, rest, ok := strings.Cut(strings.TrimPrefix(name, "aux."), ".")
			if !ok {
				continue
			}
			where, name = "aux."+p+".", rest
		}
		if k, ok := strings.CutPrefix(name, "runner."); ok {
			if _, gone := removedRunnerKeys[k]; gone {
				return fmt.Errorf("flag --%srunner.%s was removed in 0.11.0, use --%s%s", where, k, where, removedRunnerKeys[k])
			}
		}
	}
	return nil
}

// CheckRemovedArgs is checkRemovedArgs for cmd/gha-scaleset (before parsing).
func CheckRemovedArgs(args []string) error { return checkRemovedArgs(args) }

// checkRemovedEnv rejects GHA_SCALESET_RUNNER_<OLD> and
// GHA_SCALESET_AUX_<P>_RUNNER_<OLD>.
func checkRemovedEnv(environ []string) error {
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(k, "GHA_SCALESET_") {
			continue
		}
		for old, repl := range removedRunnerKeys {
			suffix := "RUNNER_" + strings.ToUpper(old)
			if k == "GHA_SCALESET_"+suffix || (strings.HasPrefix(k, "GHA_SCALESET_AUX_") && strings.HasSuffix(k, "_"+suffix)) {
				return fmt.Errorf("env %s: runner.%s was removed in 0.11.0, use %s (env %s)", k, old, repl,
					strings.Replace(k, suffix, envName(strings.Fields(repl)[0]), 1))
			}
		}
	}
	return nil
}

// envName: runner.resources.max.cpus -> RUNNER_RESOURCES_MAX_CPUS.
func envName(key string) string { return strings.ToUpper(strings.ReplaceAll(key, ".", "_")) }
