package spec

import "testing"

// RFC 007: jobs.<id>.environment is a name or {name, url}.
func TestEnvironment(t *testing.T) {
	w := mustParse(t, withJob("environment: prod"))
	if e := w.Job("a").Environment; e == nil || e.Name.Value != "prod" {
		t.Fatalf("%+v", e)
	}
	w = mustParse(t, withJob("environment: {name: \"${{ github.ref_name }}\", url: \"https://x\"}"))
	if e := w.Job("a").Environment; e.Name.Expr == nil || e.URL.Value != "https://x" {
		t.Fatalf("%+v", e)
	}
	if w = mustParse(t, minimal); w.Job("a").Environment != nil {
		t.Fatal("environment without one")
	}
}

func TestEnvironmentErrors(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"no name":     {withJob("environment: {url: x}"), "environment: needs a name"},
		"empty":       {withJob("environment: \"\""), "environment: needs a name"},
		"unknown key": {withJob("environment: {name: a, reviewers: [b]}"), "environment: unknown key \"reviewers\""},
	} {
		t.Run(name, func(t *testing.T) { expectDiag(t, c.src, c.want) })
	}
}
