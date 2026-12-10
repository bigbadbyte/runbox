package agent

import (
	"fmt"
	"strings"
	"sync"
)

// Shell is how a `run:` script is started: Args with "{0}" replaced by the
// script's path; Ext is the script file's extension.
type Shell struct {
	Args []string
	Ext  string
}

var (
	shellMu sync.RWMutex
	shells  = map[string]Shell{
		// GitHub's Linux shells (docs: "jobs.<job_id>.steps[*].shell").
		"bash":   {Args: []string{"bash", "--noprofile", "--norc", "-eo", "pipefail", "{0}"}, Ext: ".sh"},
		"sh":     {Args: []string{"sh", "-e", "{0}"}, Ext: ".sh"},
		"python": {Args: []string{"python", "{0}"}, Ext: ".py"},
		"pwsh":   {Args: []string{"pwsh", "-command", ". '{0}'"}, Ext: ".ps1"},
	}
)

// DefaultShell is the shell of a step that names none (GitHub: bash -e,
// without pipefail).
var DefaultShell = Shell{Args: []string{"bash", "-e", "{0}"}, Ext: ".sh"}

// RegisterShell adds a named shell. Duplicates panic.
func RegisterShell(name string, s Shell) {
	shellMu.Lock()
	defer shellMu.Unlock()
	if _, dup := shells[name]; dup {
		panic("agent: duplicate shell " + name)
	}
	shells[name] = s
}

// shellFor resolves a step's shell: "" is the default; a registered name;
// or a custom command line that contains {0} (split on spaces, as GitHub).
func shellFor(name string) (Shell, error) {
	if name == "" {
		return DefaultShell, nil
	}
	shellMu.RLock()
	s, ok := shells[name]
	shellMu.RUnlock()
	if ok {
		return s, nil
	}
	if strings.Contains(name, "{0}") {
		return Shell{Args: strings.Fields(name)}, nil
	}
	return Shell{}, fmt.Errorf("unknown shell %q (want one of bash, sh, python, pwsh, or a command with {0})", name)
}

// args is the command line for a script at path.
func (s Shell) args(path string) []string {
	out := make([]string, len(s.Args))
	for i, a := range s.Args {
		out[i] = strings.ReplaceAll(a, "{0}", path)
	}
	return out
}
