package cli

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
)

const runWF = `on:
  workflow_dispatch:
    inputs:
      n: {type: number, default: 1}
      flag: {type: boolean}
      color: {type: choice, options: [red, blue]}
jobs:
  build:
    runs-on: x
    outputs: {v: "${{ steps.s.outputs.v }}"}
    steps:
      - id: s
        shell: sh
        run: |
          echo "n=${{ inputs.n }} color=${{ inputs.color }} var=${{ vars.V }} tok=${{ secrets.TOKEN }}"
          echo "v=ok" >> "$GITHUB_OUTPUT"
  test:
    runs-on: x
    needs: build
    strategy: {matrix: {k: [1]}}
    steps:
      - shell: sh
        run: test "${{ needs.build.outputs.v }}" = ok
`

func runRoot(files map[string]string) Command {
	return NewGroup("runbox", "test").Add(runCmd{
		readFile: func(name string) ([]byte, error) {
			s, ok := files[name]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(s), nil
		},
		getwd:   func() (string, error) { return os.TempDir(), nil },
		environ: func() []string { return []string{"PATH=" + os.Getenv("PATH"), "USER=me", "junk"} },
	})
}

func TestRunLocal(t *testing.T) {
	files := map[string]string{"w.yml": runWF, "s.env": "# comment\n\nTOKEN=tok-9\n"}
	r := run(t, runRoot(files), "", "run", "-runner", "local", "-secret-file", "s.env", "-input", "color=blue",
		"-input", "flag=true", "-var", "V=x", "-workdir", t.TempDir(), "w.yml")
	if r.code != ExitOK || !strings.Contains(r.stdout, "n=1 color=blue var=x tok=***") ||
		!strings.Contains(r.stdout, "workflow: success") || strings.Contains(r.stdout, "tok-9") {
		t.Fatalf("%+v", r)
	}
	r = run(t, runRoot(files), "", "run", "-runner", "local", "-q", "-job", "build", "w.yml")
	if r.code != ExitOK || strings.Contains(r.stdout, "color=") || strings.Contains(r.stdout, "test") {
		t.Fatalf("%+v", r)
	}
}

func TestRunFailure(t *testing.T) {
	files := map[string]string{"w.yml": "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{shell: sh, run: 'echo hi; exit 3'}]\n"}
	r := run(t, runRoot(files), "", "run", "-runner", "local", "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stdout, "process exited with code 3") || !strings.Contains(r.stdout, "◀ failure") ||
		!strings.Contains(r.stdout, "workflow: failure") {
		t.Fatalf("%+v", r)
	}
}

func TestRunDryRun(t *testing.T) {
	r := run(t, runRoot(map[string]string{"w.yml": runWF}), "", "run", "-dry-run", "w.yml")
	if r.code != ExitOK || r.stdout != "build\ntest (needs build) [matrix]\n" {
		t.Fatalf("%+v", r)
	}
}

func TestRunErrors(t *testing.T) {
	files := map[string]string{"w.yml": runWF, "bad.yml": "jobs: [", "bad.env": "nokey\n",
		"req.yml": "on:\n  workflow_call:\n    inputs: {r: {type: string, required: true}}\njobs:\n  a: {runs-on: x, steps: [{run: x}]}\n"}
	for name, c := range map[string]struct {
		args []string
		code int
		want string
	}{
		"no file":     {[]string{"run"}, ExitUsage, "usage"},
		"bad flag":    {[]string{"run", "-nope"}, ExitUsage, "flag provided"},
		"missing":     {[]string{"run", "-dry-run", "x.yml"}, ExitFail, "not exist"},
		"invalid":     {[]string{"run", "bad.yml"}, ExitFail, "error"},
		"unknown job": {[]string{"run", "-job", "zz", "w.yml"}, ExitFail, "zz"},
		"runner":      {[]string{"run", "w.yml"}, ExitFail, "-runner \"\""},
		"secret file": {[]string{"run", "-runner", "local", "-secret-file", "nofile", "w.yml"}, ExitFail, "-secret-file"},
		"secret line": {[]string{"run", "-runner", "local", "-secret-file", "bad.env", "w.yml"}, ExitFail, "bad.env:1"},
		"input pair":  {[]string{"run", "-runner", "local", "-input", "x", "w.yml"}, ExitFail, "name=value"},
		"undeclared":  {[]string{"run", "-runner", "local", "-input", "x=1", "w.yml"}, ExitFail, "no such input"},
		"number":      {[]string{"run", "-runner", "local", "-input", "n=x", "w.yml"}, ExitFail, "not a number"},
		"boolean":     {[]string{"run", "-runner", "local", "-input", "flag=x", "w.yml"}, ExitFail, "true or false"},
		"choice":      {[]string{"run", "-runner", "local", "-input", "color=x", "w.yml"}, ExitFail, "options"},
		"var":         {[]string{"run", "-runner", "local", "-var", "=1", "w.yml"}, ExitFail, "-var"},
		"required":    {[]string{"run", "-runner", "local", "req.yml"}, ExitFail, "required"},
	} {
		t.Run(name, func(t *testing.T) {
			r := run(t, runRoot(files), "", c.args...)
			if r.code != c.code || !strings.Contains(r.stderr, c.want) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestRunWorkdirErrors(t *testing.T) {
	files := map[string]string{"w.yml": runWF}
	cmd := runCmd{readFile: func(string) ([]byte, error) { return []byte(files["w.yml"]), nil },
		getwd: func() (string, error) { return "", errors.New("gone") }, environ: os.Environ}
	r := run(t, NewGroup("runbox", "t").Add(cmd), "", "run", "-runner", "local", "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stderr, "gone") {
		t.Fatalf("%+v", r)
	}
	RegisterRunner("test-broken", func(RunContext) (exec.Runner, error) { return nil, errors.New("no hub") })
	r = run(t, runRoot(files), "", "run", "-runner", "test-broken", "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stderr, "no hub") {
		t.Fatalf("%+v", r)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("want duplicate panic")
		}
	}()
	RegisterRunner("local", nil)
}

func TestRunDefaultsAndPrinter(t *testing.T) {
	c := runCmd{}.withDefaults()
	if c.readFile == nil || c.getwd == nil || c.environ == nil {
		t.Fatal("defaults")
	}
	var b strings.Builder
	p := newPrinter(&b, false)
	p.event("a", agent.Event{Type: agent.EvAnnot, Level: "warning", Text: "w"})
	p.report(&exec.Report{Result: exec.Failure, Jobs: []*exec.JobReport{{ID: "a", Result: exec.Failure, Err: errors.New("e"),
		Instances: []exec.InstanceReport{{Name: "a", Err: errors.New("ie")}}}}})
	if got := b.String(); !strings.Contains(got, "[a] warning: w") || !strings.Contains(got, "a: e") || !strings.Contains(got, "  a: ie") {
		t.Fatal(got)
	}
	var m multiFlag
	_ = m.Set("x")
	if m.String() != "x" {
		t.Fatal(m)
	}
}
