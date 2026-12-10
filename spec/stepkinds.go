package spec

import (
	"regexp"
	"strings"
)

// Built-in step kinds (RFC 003 design 3). GitHub actions (owner/repo@ref)
// are accepted and warned: running them is a later ticket (Q21).
func init() {
	for _, k := range []StepKind{runKind{}, dockerKind{}, localKind{}, actionKind{}} {
		RegisterStepKind(k)
	}
}

type runKind struct{}

func (runKind) Name() string        { return "run" }
func (runKind) Claims(s *Step) bool { return s.Run != nil }
func (runKind) Validate(r Reporter, s *Step) {
	if len(s.With) > 0 {
		r.Errorf(s.At, "step: \"with\" needs \"uses\"")
	}
}

func usesPrefix(s *Step, p string) bool {
	return s.Uses != nil && s.Run == nil && strings.HasPrefix(s.Uses.Value, p)
}

type dockerKind struct{}

func (dockerKind) Name() string        { return "docker" }
func (dockerKind) Claims(s *Step) bool { return usesPrefix(s, "docker://") }
func (dockerKind) Validate(r Reporter, s *Step) {
	if strings.TrimPrefix(s.Uses.Value, "docker://") == "" {
		r.Errorf(s.Uses.At, "uses: docker:// needs an image")
	}
	for k := range s.With {
		if k != "args" && k != "entrypoint" {
			r.Warnf(s.Uses.At, "uses: docker:// takes only with.args and with.entrypoint, not with.%s", k)
		}
	}
}

// localKind is `uses: ./path`: a composite action or workflow in the repository.
type localKind struct{}

func (localKind) Name() string        { return "local" }
func (localKind) Claims(s *Step) bool { return usesPrefix(s, "./") }
func (localKind) Validate(r Reporter, s *Step) {
	for _, part := range strings.Split(s.Uses.Value, "/") {
		if part == ".." {
			r.Errorf(s.Uses.At, "uses: %q leaves the repository", s.Uses.Value)
			return
		}
	}
}

var actionRef = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(/[^@]+)?@[^@\s]+$`)

// actionKind is `uses: owner/repo[/path]@ref`: any uses without a
// scheme (`docker:`, ...) that is not a local path.
type actionKind struct{}

func (actionKind) Name() string { return "action" }
func (actionKind) Claims(s *Step) bool {
	return s.Uses != nil && s.Run == nil && !strings.HasPrefix(s.Uses.Value, "./") && !strings.Contains(s.Uses.Value, ":")
}
func (actionKind) Validate(r Reporter, s *Step) {
	if !actionRef.MatchString(s.Uses.Value) {
		r.Errorf(s.Uses.At, "uses: %q is not owner/repo[/path]@ref, ./path or docker://image", s.Uses.Value)
		return
	}
	r.Warnf(s.Uses.At, "uses: %s: GitHub actions are parsed but not run by runbox yet", s.Uses.Value)
}
