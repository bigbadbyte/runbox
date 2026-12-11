package trigger

import (
	"testing"

	"github.com/bigbadbyte/runbox/spec"
)

func parse(t *testing.T, on string) *spec.Workflow {
	t.Helper()
	wf, ds := spec.Parse("ci", []byte("on:\n"+on+"\njobs:\n  a: {runs-on: x, steps: [{run: \"true\"}]}\n"))
	if ds.HasErrors() {
		t.Fatal(ds.Errors())
	}
	return wf
}

func TestMatches(t *testing.T) {
	push := func(ref string, paths ...string) Event { return Event{Name: "push", Ref: ref, Paths: paths} }
	pr := func(action string) Event { return Event{Name: "pull_request", Action: action, Ref: "refs/heads/main"} }
	run := func(wf, branch string) Event {
		return Event{Name: "workflow_run", Action: "completed", Workflow: wf, HeadBranch: branch}
	}
	for _, c := range []struct {
		on   string
		e    Event
		want bool
	}{
		{"  push:", push("refs/heads/x"), true},
		{"  push: {branches: [main]}", push("refs/heads/main"), true},
		{"  push: {branches: [main]}", push("refs/heads/dev"), false},
		{"  push: {branches: [main]}", push("refs/tags/v1"), false},
		{"  push: {tags: ['v*']}", push("refs/tags/v1"), true},
		{"  push: {tags: ['v*']}", push("refs/heads/v1"), false},
		{"  push: {branches: ['releases/**', '!releases/**-alpha']}", push("refs/heads/releases/1/x"), true},
		{"  push: {branches: ['releases/**', '!releases/**-alpha']}", push("refs/heads/releases/1-alpha"), false},
		{"  push: {branches-ignore: ['dev*']}", push("refs/heads/devel"), false},
		{"  push: {branches-ignore: ['dev*']}", push("refs/heads/main"), true},
		{"  push: {paths: ['docs/**']}", push("refs/heads/main", "src/a.go", "docs/x/y.md"), true},
		{"  push: {paths: ['docs/**']}", push("refs/heads/main", "src/a.go"), false},
		{"  push: {paths: ['docs/**']}", push("refs/heads/main"), false},
		{"  push: {paths-ignore: ['*.md']}", push("refs/heads/main", "a.md"), false},
		{"  push: {paths-ignore: ['*.md']}", push("refs/heads/main", "a.md", "b.go"), true},
		{"  pull_request:", pr("opened"), true},
		{"  pull_request:", pr("closed"), false},
		{"  pull_request: {types: [closed]}", pr("closed"), true},
		{"  pull_request: {branches: [dev]}", pr("opened"), false},
		{"  workflow_dispatch:", push("refs/heads/main"), false},
		{"  discussion:", Event{Name: "discussion"}, false}, // known to GitHub, never fired by runbox
		{"  push:", Event{Name: "discussion"}, false},
		{"  issues:", Event{Name: "issues", Action: "opened"}, true},
		{"  issues: {types: [labeled]}", Event{Name: "issues", Action: "opened"}, false},
		{"  issues: {types: [labeled, opened]}", Event{Name: "issues", Action: "opened"}, true},
		{"  release: {types: published}", Event{Name: "release", Action: "published"}, true},
		{"  merge_group:", Event{Name: "merge_group", Action: "checks_requested"}, true},
		{"  workflow_run: {workflows: [ci]}", run("ci", "main"), true},
		{"  workflow_run: {workflows: [ci]}", run("lint", "main"), false},
		{"  workflow_run: {workflows: ['c*']}", run("ci", "main"), true},
		{"  workflow_run: {workflows: [ci], types: [requested]}", run("ci", "main"), false},
		{"  workflow_run: {workflows: [ci], branches: [main]}", run("ci", "main"), true},
		{"  workflow_run: {workflows: [ci], branches: [main]}", run("ci", "dev"), false},
		{"  workflow_run: {workflows: [ci], branches-ignore: [dev]}", run("ci", "dev"), false},
	} {
		if got := Matches(parse(t, c.on), c.e); got != c.want {
			t.Errorf("%s / %+v: %v", c.on, c.e, got)
		}
	}
}

// A filter that gets no configuration (a hand-built Trigger) matches as an
// empty one.
func TestFilterNilConfig(t *testing.T) {
	if !refFilter(nil)(nil, Event{Ref: "refs/heads/x"}) || !activityFilter(nil, Event{Action: "opened"}) {
		t.Fatal("nil config")
	}
}

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		p, s string
		want bool
	}{
		{"main", "main", true},
		{"feature/*", "feature/a", true},
		{"feature/*", "feature/a/b", false},
		{"**", "a/b/c", true},
		{"v[12].*", "v1.0", true},
		{"v[12].*", "v3.0", false},
		{"v1.?", "v1.", true},
		{"ab+c", "abbbc", true},
		{"a.b", "axb", false},
		{"[x", "[x", false},
	} {
		if got := Glob(c.p, c.s); got != c.want {
			t.Errorf("%s %s: %v", c.p, c.s, got)
		}
	}
}
