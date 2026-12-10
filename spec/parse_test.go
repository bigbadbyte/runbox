package spec

import (
	"strings"
	"testing"
)

const minimal = "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo\n"

// diagsOf parses src and returns its diagnostics as strings.
func diagsOf(t *testing.T, src string) (*Workflow, []string) {
	t.Helper()
	w, ds := Parse("w.yml", []byte(src))
	var out []string
	for _, d := range ds {
		out = append(out, d.String())
	}
	return w, out
}

func mustParse(t *testing.T, src string) *Workflow {
	t.Helper()
	w, ds := Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("errors:\n%s", ds)
	}
	return w
}

// expectDiag asserts one diagnostic contains want (with "line:col: " prefix).
func expectDiag(t *testing.T, src, want string) {
	t.Helper()
	_, ds := diagsOf(t, src)
	for _, d := range ds {
		if strings.Contains(d, want) {
			return
		}
	}
	t.Errorf("want %q in:\n%s\n--- source:\n%s", want, strings.Join(ds, "\n"), src)
}

func TestParseMinimal(t *testing.T) {
	w := mustParse(t, minimal)
	j := w.Job("a")
	if w.Strict() || len(w.On) != 1 || w.On[0].Event != "push" || !w.On[0].Known || j == nil ||
		j.RunsOn[0].Value != "x" || j.Steps[0].Kind != "run" || j.Steps[0].Run.Value != "echo" || w.Job("b") != nil {
		t.Fatalf("%+v", w)
	}
	if j.At != (Pos{Line: 3, Col: 3}) || j.Steps[0].At != (Pos{Line: 6, Col: 9}) {
		t.Fatalf("positions %+v %+v", j.At, j.Steps[0].At)
	}
}

func TestParseGitHubKeys(t *testing.T) {
	src := `name: CI
run-name: build ${{ github.ref }}
on:
  push: {branches: [main], paths: ['**.go']}
  pull_request: {types: [opened]}
  workflow_dispatch:
    inputs:
      level: {type: choice, options: [a, b], default: a, required: true, description: d}
      n: {type: number, default: 1}
  schedule: [{cron: '0 */6 * * MON-FRI'}]
env: {A: "1"}
defaults: {run: {shell: bash, working-directory: src}}
concurrency: {group: "${{ github.ref }}", cancel-in-progress: true}
jobs:
  build:
    name: Build ${{ matrix.go }}
    runs-on: [self-hosted, linux]
    timeout-minutes: 30
    continue-on-error: ${{ matrix.go == '1.24' }}
    env: {B: "${{ vars.A }}"}
    container: {image: golang, env: {X: y}, ports: [80], volumes: [/a:/b], options: --cpus 1, credentials: {username: u}}
    services:
      db: postgres
    strategy:
      fail-fast: false
      max-parallel: 2
      matrix:
        go: ['1.24', '1.25']
        os: [linux]
        exclude: [{go: '1.24'}]
    outputs:
      v: ${{ steps.ver.outputs.v }}
    concurrency: ci
    steps:
      - uses: actions/checkout@v4
        with: {fetch-depth: 0}
      - id: ver
        name: version
        run: echo "v=1" >> $GITHUB_OUTPUT
        shell: bash
        working-directory: .
        env: {C: "${{ matrix.os }}"}
        timeout-minutes: 5
        continue-on-error: true
      - if: steps.ver.outputs.v == '1' && success()
        uses: docker://alpine:3
        with: {args: echo hi}
      - uses: ./.github/actions/x
  call:
    needs: build
    if: ${{ needs.build.outputs.v != '' && always() }}
    uses: ./.github/workflows/reuse.yml
    with: {x: "${{ needs.build.result }}"}
    secrets: inherit
  group:
    runs-on: {group: big, labels: linux}
    needs: [build, call]
    steps: [{run: "echo ${{ needs.call.result }}"}]
`
	w := mustParse(t, src)
	b, c, g := w.Job("build"), w.Job("call"), w.Job("group")
	in := w.On[2].Config.(*Dispatch).Inputs
	kinds := []string{b.Steps[0].Kind, b.Steps[1].Kind, b.Steps[2].Kind, b.Steps[3].Kind}
	expectAll(t, map[string]bool{
		"name":          w.Name.Value == "CI",
		"run-name":      w.RunName.Expr != nil,
		"on":            len(w.On) == 4,
		"env":           w.Env["A"].Value == "1",
		"defaults":      w.Defaults.Shell.Value == "bash",
		"concurrency":   w.Concurrency.CancelInProgress.Value,
		"inputs":        len(in) == 2 && in[0].Type == "choice" && in[0].Required && in[0].Default == "a" && in[1].Default == 1.0,
		"timeout":       b.TimeoutMinutes.Value == 30,
		"continue":      b.ContinueOnError.Expr != nil,
		"container":     b.Container.Image.Value == "golang" && b.Services["db"].Image.Value == "postgres",
		"strategy":      !b.Strategy.FailFast.Value && b.Strategy.MaxParallel.Value == 2 && len(b.Strategy.Matrix.Exclude) == 1,
		"matrix keys":   strings.Join(b.Strategy.Matrix.Keys, ",") == "go,os",
		"job conc":      b.Concurrency.Group.Value == "ci",
		"step kinds":    strings.Join(kinds, ",") == "action,run,docker,local",
		"bare if":       b.Steps[2].If.Expr != nil,
		"call":          c.InheritSecrets && c.Uses.Value != "" && c.If.Expr != nil,
		"runs-on group": g.RunsOnGroup.Value == "big" && g.RunsOn[0].Value == "linux",
	})
}

func TestParseErrorsWithPositions(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"yaml":          {"on: [\n", "w.yml:1:1: error: yaml: line 1:"},
		"empty":         {"", "w.yml:1:1: error: empty document"},
		"not a mapping": {"- a\n", "1:1: error: workflow: want a mapping, got a list"},
		"no on":         {"jobs: {a: {runs-on: x, steps: [{run: a}]}}\n", "needs \"on\""},
		"no jobs":       {"on: push\n", "needs at least one job"},
		"unknown key": {minimal + "bogus: 1\n",
			"7:1: error: workflow: unknown key \"bogus\" (known: apiVersion, concurrency"},
		"unknown job":    {"on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: a}]\n    needs: zz\n", "6:12: error: jobs.a.needs: unknown job \"zz\""},
		"job key":        {strings.Replace(minimal, "runs-on: x", "runs_on: x", 1), "4:5: error: jobs.a: unknown key \"runs_on\""},
		"no runs-on":     {strings.Replace(minimal, "runs-on: x", "name: x", 1), "jobs.a: needs \"runs-on\""},
		"no steps":       {"on: push\njobs:\n  a: {runs-on: x}\n", "jobs.a: needs \"steps\" or \"uses\""},
		"uses and steps": {strings.Replace(minimal, "runs-on: x", "uses: ./w.yml", 1), "can't be used together"},
		"bad id":         {strings.Replace(minimal, "  a:", "  1a:", 1), "a job id starts with"},
		"dup step id":    {strings.Replace(minimal, "- run: echo", "- {id: s, run: a}\n      - {id: s, run: b}", 1), "duplicate step id \"s\""},
		"dup key":        {minimal + "on: pull_request\n", "7:1: error: workflow: duplicate key \"on\""},
		"step neither":   {strings.Replace(minimal, "- run: echo", "- name: x", 1), "step: needs \"run\" or \"uses\""},
		"run and uses":   {strings.Replace(minimal, "- run: echo", "- {run: a, uses: b/c@d}", 1), "\"run\" and \"uses\" can't be used together"},
		"with on run":    {strings.Replace(minimal, "- run: echo", "- {run: a, with: {x: 1}}", 1), "\"with\" needs \"uses\""},
		"bad action":     {strings.Replace(minimal, "- run: echo", "- uses: checkout", 1), "6:15: error: uses: \"checkout\" is not owner/repo"},
		"empty docker":   {strings.Replace(minimal, "- run: echo", "- uses: docker://", 1), "uses: docker:// needs an image"},
		"docker with":    {strings.Replace(minimal, "- run: echo", "- {uses: docker://a, with: {x: 1}}", 1), "takes only with.args"},
		"steps scalar":   {strings.Replace(minimal, "steps:\n      - run: echo", "steps: x", 1), "steps: want a list, got a scalar"},
		"env list":       {minimal + "env: [a]\n", "env: want a mapping, got a list"},
		"string map":     {minimal + "env: {A: [1]}\n", "env.A: want a string, got a list"},
		"number":         {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    timeout-minutes: soon", 1), "timeout-minutes: want a number, got \"soon\""},
		"bool":           {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    continue-on-error: maybe", 1), "want true or false, got \"maybe\""},
		"uses expr":      {strings.Replace(minimal, "- run: echo", "- uses: \"${{ x }}\"", 1), "uses: expressions are not allowed here"},
		"cycle": {"on: push\njobs:\n  a: {runs-on: x, needs: b, steps: [{run: a}]}\n  b: {runs-on: x, needs: a, steps: [{run: a}]}\n",
			"3:3: error: jobs: needs cycle a -> b -> a"},
		"secrets map":    {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    secrets: inherit", 1), "a mapping or \"inherit\" needs \"uses\""},
		"secrets scalar": {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    secrets: all", 1), "secrets: want a list of secret names"},
		"matrix scalar": {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    strategy: {matrix: {os: linux}}", 1),
			"strategy.matrix.os: want a list or an expression"},
		"matrix include": {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    strategy: {matrix: {include: {a: 1}}}", 1),
			"strategy.matrix.include: want a list of mappings"},
	} {
		t.Run(name, func(t *testing.T) { expectDiag(t, c.src, c.want) })
	}
}

func TestIgnoredKeys(t *testing.T) {
	src := "permissions: {contents: read}\n" + strings.Replace(minimal, "runs-on: x", "runs-on: x\n    permissions: write-all\n    environment: prod", 1)
	w, ds := Parse("w.yml", []byte(src))
	if ds.HasErrors() || len(ds) != 3 || ds[0].Pos != (Pos{1, 1}) || !strings.Contains(ds[0].Msg, "workflow.permissions is ignored") {
		t.Fatalf("%s", ds)
	}
	strict := "apiVersion: runbox/v1\nkind: Workflow\n" + src
	w, ds = Parse("w.yml", []byte(strict))
	if !w.Strict() || len(ds.Errors()) != 3 || !strings.Contains(ds.Errors()[0].Msg, "strict mode: remove it") {
		t.Fatalf("%s", ds)
	}
	expectDiag(t, "apiVersion: v2\nkind: Job\n"+minimal, "1:13: error: apiVersion: want \"runbox/v1\", got \"v2\"")
	expectDiag(t, "apiVersion: v2\nkind: Job\n"+minimal, "2:7: error: kind: want \"Workflow\", got \"Job\"")
}

func TestAnchorsAndMergeKeys(t *testing.T) {
	src := `on: push
jobs:
  a: &job
    runs-on: x
    steps: &steps
      - run: echo
  b:
    <<: *job
    runs-on: y
  c:
    <<: [*job]
    steps: *steps
`
	w := mustParse(t, src)
	b, c := w.Job("b"), w.Job("c")
	if b.RunsOn[0].Value != "y" || len(b.Steps) != 1 || c.RunsOn[0].Value != "x" || len(c.Steps) != 1 {
		t.Fatalf("%+v %+v", b, c)
	}
	expectDiag(t, "on: push\nx: &s [1]\n", "workflow: unknown key \"x\"")
}

func TestDecoderEdges(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"local escape": {strings.Replace(minimal, "- run: echo", "- uses: ./a/../../b", 1), "uses: \"./a/../../b\" leaves the repository"},
		"name list":    {minimal + "name: [a]\n", "name: want a string, got a list"},
		"name alias":   {"x: &a [1]\n" + minimal + "name: *a\n", "name: want a string, got a list"},
		"null name":    {minimal + "run-name:\n", ""},
		"bad tag": {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    strategy: {matrix: {include: [{a: !!int x}]}}", 1),
			"cannot decode !!str `x` as a !!int"},
		"volumes scalar": {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    volumes: [a]", 1), "volumes[]: want a mapping, got a scalar"},
		"include expr":   {strings.Replace(minimal, "runs-on: x", "runs-on: x\n    strategy: {matrix: {include: \"${{ nope }}\"}}", 1), "unknown context \"nope\""},
	} {
		t.Run(name, func(t *testing.T) {
			if c.want == "" {
				mustParse(t, c.src)
				return
			}
			expectDiag(t, c.src, c.want)
		})
	}
	w := mustParse(t, strings.Replace(minimal, "runs-on: x", "runs-on: x\n    secrets: []", 1))
	if s := w.Job("a").Ext.Secrets; s == nil || len(s) != 0 {
		t.Fatal(s)
	}
	d := &Decoder{lines: []string{"  a"}}
	if d.indent(0) != 0 || d.indent(2) != 0 || d.indent(1) != 2 {
		t.Fatal("indent")
	}
	if (Diagnostics{{Severity: Warning}}).HasErrors() || Error.String() != "error" {
		t.Fatal("severity")
	}
}

func TestDiagnosticsSorted(t *testing.T) {
	ds := Diagnostics{
		{Pos: Pos{2, 1}, Msg: "b"}, {Pos: Pos{1, 5}, Msg: "c"}, {Pos: Pos{1, 5}, Severity: Error, Msg: "z"},
		{Pos: Pos{1, 5}, Msg: "a"}, {Pos: Pos{1, 1}, Msg: "d"},
	}.sorted()
	var got []string
	for _, d := range ds {
		got = append(got, d.Msg)
	}
	if strings.Join(got, "") != "dzacb" || len(ds.Errors()) != 1 {
		t.Fatal(got)
	}
}

// expectAll fails for every named check that is false.
func expectAll(t *testing.T, checks map[string]bool) {
	t.Helper()
	for name, ok := range checks {
		if !ok {
			t.Errorf("check %q failed", name)
		}
	}
}
