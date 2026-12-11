package cli

import (
	"strings"
	"testing"
)

func (f *apiFixture) wfRoot() Command {
	r := f.remote()
	return NewGroup("runbox", "test").Add(submitCmd{r}).Add(workflowGroup(r))
}

// Push, list, show; a run submitted by name runs the registered source.
func TestWorkflowsCmd(t *testing.T) {
	f := newAPI(t, true)
	r := run(t, f.wfRoot(), "", "workflows", "push", "ci.yml")
	v1, state, _ := strings.Cut(strings.TrimSpace(r.stdout), "  ")
	if r.code != ExitOK || len(v1) != 64 || state != "new" {
		t.Fatal(r)
	}
	if r := run(t, f.wfRoot(), "", "workflows", "push", "ci.yml"); r.code != ExitOK || r.stdout != v1+"  exists\n" {
		t.Fatal("re-push:", r)
	}
	if r := run(t, f.wfRoot(), "", "workflows", "push", "-name", "ci", "bad.yml"); r.code != ExitOK {
		t.Fatal(r)
	}
	checkWorkflowViews(t, f, v1)
	checkSubmitRegistered(t, f, v1)
}

func checkWorkflowViews(t *testing.T, f *apiFixture, v1 string) {
	t.Helper()
	r := run(t, f.wfRoot(), "", "workflows", "list")
	if lines := strings.Split(strings.TrimSpace(r.stdout), "\n"); r.code != ExitOK || len(lines) != 2 || !strings.HasPrefix(lines[1], "ci  "+v1) {
		t.Fatal("list:", r)
	}
	if r := run(t, f.wfRoot(), "", "workflows", "list", "-json", "ci"); r.code != ExitOK || !strings.Contains(r.stdout, `"version": "`+v1) {
		t.Fatal("list -json:", r)
	}
	if r := run(t, f.wfRoot(), "", "workflows", "show", "ci"); r.code != ExitOK || r.stdout != failing {
		t.Fatal("show newest:", r)
	}
	if r := run(t, f.wfRoot(), "", "workflows", "show", "-version", v1, "ci"); r.code != ExitOK || r.stdout != withInput {
		t.Fatal("show pinned:", r)
	}
	if r := run(t, f.wfRoot(), "", "workflows", "show", "-json", "ci"); r.code != ExitOK || !strings.Contains(r.stdout, `"source": "on: push`) {
		t.Fatal("show -json:", r)
	}
}

func checkSubmitRegistered(t *testing.T, f *apiFixture, v1 string) {
	t.Helper()
	if r := run(t, f.wfRoot(), "", "submit", "-f", "-registered", "ci"); r.code != ExitFail || !strings.Contains(r.stdout, "ran exit 3") {
		t.Fatal("submit newest:", r)
	}
	r := run(t, f.wfRoot(), "", "submit", "-f", "-version", v1, "-input", "x=1", "ci")
	if r.code != ExitOK || !strings.Contains(r.stdout, "ran echo") {
		t.Fatal("submit pinned:", r)
	}
}

func TestWorkflowsCmdErrors(t *testing.T) {
	f := newAPI(t, false)
	for _, args := range [][]string{{"workflows", "push"}, {"workflows", "push", "-bogus"}, {"workflows", "list", "a", "b"},
		{"workflows", "list", "-bogus"}, {"workflows", "show"}, {"workflows", "show", "-bogus"}} {
		if r := run(t, f.wfRoot(), "", args...); r.code != ExitUsage {
			t.Errorf("%v: %+v", args, r)
		}
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"workflows", "push", "nope.yml"}, "no file nope.yml"},
		{[]string{"workflows", "push", "-name", ".x", "ci.yml"}, "400"},
		{[]string{"workflows", "show", "zz"}, "404"},
		{[]string{"workflows", "list", ".x"}, ""},
		{[]string{"submit", "-registered", "zz"}, "404"},
	} {
		r := run(t, f.wfRoot(), "", c.args...)
		if c.want == "" {
			if r.code != ExitOK {
				t.Errorf("%v: %+v", c.args, r)
			}
			continue
		}
		if r.code != ExitFail || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%v: %+v", c.args, r)
		}
	}
	delete(f.env, EnvToken)
	for _, cmd := range []string{"workflows push ci.yml", "workflows list", "workflows show ci"} {
		if r := run(t, f.wfRoot(), "", strings.Fields(cmd)...); r.code != ExitFail || !strings.Contains(r.stderr, "no API token") {
			t.Errorf("%s: %+v", cmd, r)
		}
	}
}
