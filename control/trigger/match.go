package trigger

import (
	"regexp"
	"strings"

	"github.com/bigbadbyte/runbox/spec"
)

// Event is a forge event, as a Forge parsed it.
type Event struct {
	Name     string // push, pull_request, pull_request_target, …
	Delivery string // the forge's delivery ID (one firing per delivery)
	Action   string // pull_request: opened, synchronize, …
	// Ref: push: the pushed ref (refs/heads/main, refs/tags/v1); pull
	// requests: the base branch (refs/heads/main).
	Ref   string
	Paths []string // changed files; nil: unknown (a paths filter then doesn't match)
	// Fork: the change comes from another repository (a fork pull request).
	Fork bool
	// workflow_run: the forge workflow that ran, and its head branch.
	Workflow, HeadBranch string
	Payload              map[string]any // the github context: event, ref, sha, …
}

// Filter reports whether an event's `on:` configuration (what its
// spec.TriggerKind decoded) lets e fire.
type Filter func(config any, e Event) bool

var filters = map[string]Filter{
	"push":                refFilter(nil),
	"pull_request":        refFilter(prTypes),
	"pull_request_target": refFilter(prTypes),
}

// RegisterFilter sets how the events named event match (add an event: a
// spec trigger kind, a Forge that parses it, and a Filter).
func RegisterFilter(event string, f Filter) { filters[event] = f }

// prTypes are the pull request actions that fire without `types:`.
var prTypes = []string{"opened", "synchronize", "reopened"}

// Matches reports whether the workflow's `on:` fires for e. Events with no
// Filter never fire from a forge.
func Matches(wf *spec.Workflow, e Event) bool {
	f, ok := filters[e.Name]
	if !ok {
		return false
	}
	for _, t := range wf.On {
		if t.Event == e.Name && t.Known && f(t.Config, e) {
			return true
		}
	}
	return false
}

// refFilter matches push and pull requests: actions (none: no action
// check), branches, tags and paths.
func refFilter(defaultTypes []string) Filter {
	return func(config any, e Event) bool {
		f, _ := config.(*spec.RefFilter)
		if f == nil {
			f = &spec.RefFilter{}
		}
		if defaultTypes != nil && !actionMatches(values(f.Types), defaultTypes, e.Action) {
			return false
		}
		return refMatches(f, e.Ref) && pathsMatch(values(f.Paths), values(f.PathsIgnore), e.Paths)
	}
}

// actionMatches: action is one of types (none given: of defaults; nil
// defaults: any action).
func actionMatches(types, defaults []string, action string) bool {
	if len(types) == 0 {
		if defaults == nil {
			return true
		}
		types = defaults
	}
	for _, t := range types {
		if t == action {
			return true
		}
	}
	return false
}

// refMatches applies branches/tags (and their -ignore forms). As GitHub's:
// with only branch filters tags don't fire, and the other way round.
func refMatches(f *spec.RefFilter, ref string) bool {
	branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
	tag, isTag := strings.CutPrefix(ref, "refs/tags/")
	hasBranch, hasTag := len(f.Branches)+len(f.BranchesIgnore) > 0, len(f.Tags)+len(f.TagsIgnore) > 0
	switch {
	case isBranch && hasBranch:
		return listMatches(values(f.Branches), values(f.BranchesIgnore), branch)
	case isTag && hasTag:
		return listMatches(values(f.Tags), values(f.TagsIgnore), tag)
	default:
		return !hasBranch && !hasTag
	}
}

// listMatches: name matches the include patterns (the last matching one
// decides; "!pattern" excludes) or, with ignore patterns, none of those.
func listMatches(include, ignore []string, name string) bool {
	if len(ignore) > 0 {
		return !matchAny(ignore, name)
	}
	return matchAny(include, name)
}

func matchAny(patterns []string, name string) bool {
	in := false
	for _, p := range patterns {
		if neg, ok := strings.CutPrefix(p, "!"); ok {
			if Glob(neg, name) {
				in = false
			}
		} else if Glob(p, name) {
			in = true
		}
	}
	return in
}

// pathsMatch: some changed file matches paths, or not every file matches
// paths-ignore. Unknown files (nil) match no filter.
func pathsMatch(paths, ignore, files []string) bool {
	if len(paths) == 0 && len(ignore) == 0 {
		return true
	}
	for _, f := range files {
		if len(ignore) > 0 && !matchAny(ignore, f) || len(paths) > 0 && matchAny(paths, f) {
			return true
		}
	}
	return false
}

// Glob matches a GitHub filter pattern: ** any characters, * any but '/',
// ? and + repeat the character before, [...] a class.
func Glob(pattern, name string) bool {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case strings.HasPrefix(pattern[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?' || c == '+':
			b.WriteByte(c)
		case c == '[':
			end := strings.IndexByte(pattern[i:], ']')
			if end < 0 {
				return false
			}
			b.WriteString(pattern[i : i+end+1])
			i += end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(name)
}

func values(ss []spec.String) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = s.Value
	}
	return out
}
