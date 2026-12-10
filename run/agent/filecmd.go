package agent

import (
	"fmt"
	"strings"
)

// File commands: a step writes to files named by these variables; the
// agent reads them after the step. RUNBOX_* are aliases (same files).
var fileCommands = []struct{ github, runbox string }{
	{"GITHUB_OUTPUT", "RUNBOX_OUTPUT"},
	{"GITHUB_ENV", "RUNBOX_ENV"},
	{"GITHUB_PATH", "RUNBOX_PATH"},
	{"GITHUB_STEP_SUMMARY", "RUNBOX_STEP_SUMMARY"},
	{"GITHUB_STATE", "RUNBOX_STATE"},
}

// ParseKeyValues reads GITHUB_OUTPUT / GITHUB_ENV content: `name=value`
// lines and `name<<DELIM` ... `DELIM` blocks (multi-line values).
func ParseKeyValues(s string) (map[string]string, error) {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if strings.TrimSpace(l) == "" {
			continue
		}
		eq, heredoc := strings.Index(l, "="), strings.Index(l, "<<")
		switch {
		case heredoc > 0 && (eq < 0 || heredoc < eq):
			k, delim := l[:heredoc], l[heredoc+2:]
			v, next, err := readHeredoc(lines, i+1, delim)
			if err != nil {
				return nil, fmt.Errorf("line %d: %s: %w", i+1, k, err)
			}
			out[k], i = v, next
		case eq > 0:
			out[l[:eq]] = l[eq+1:]
		default:
			return nil, fmt.Errorf("line %d: want name=value or name<<DELIMITER", i+1)
		}
	}
	return out, nil
}

// readHeredoc returns the lines from start up to the delimiter line, and
// the delimiter's index.
func readHeredoc(lines []string, start int, delim string) (string, int, error) {
	if delim == "" {
		return "", 0, fmt.Errorf("empty delimiter")
	}
	for j := start; j < len(lines); j++ {
		if lines[j] == delim {
			return strings.Join(lines[start:j], "\n"), j, nil
		}
	}
	return "", 0, fmt.Errorf("no closing %q", delim)
}

// ParsePath reads GITHUB_PATH: one directory per line.
func ParsePath(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
