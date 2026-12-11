package spec

import (
	"strings"
	"testing"
)

const compositeYml = `name: greet
description: says hello
author: me
branding: {icon: x}
inputs:
  who: {description: whom, required: true}
  greeting: {default: "hi ${{ github.actor }}", deprecationMessage: use who}
  loud: {required: "True"}
outputs:
  said: {description: what, value: "${{ steps.say.outputs.text }}"}
runs:
  using: composite
  steps:
    - id: say
      shell: bash
      run: echo "text=${{ inputs.greeting }} ${{ inputs.who }}" >> "$GITHUB_OUTPUT"
    - uses: actions/checkout@v4
      with: {path: x}
`

func TestParseComposite(t *testing.T) {
	a, ds := ParseAction("action.yml", []byte(compositeYml))
	if ds.HasErrors() || len(ds) != 0 {
		t.Fatal(ds)
	}
	checkInputs(t, a)
	if a.Outputs["said"].Value.Expr == nil || a.Outputs["said"].Description != "what" {
		t.Fatalf("%+v", a.Outputs)
	}
	if a.Runs.Using != "composite" || len(a.Runs.Steps) != 2 || a.Runs.Steps[1].Kind != "action" || a.Runs.Steps[0].ID.Value != "say" {
		t.Fatalf("%+v", a.Runs)
	}
}

func checkInputs(t *testing.T, a *Action) {
	t.Helper()
	who, greet := a.Inputs["who"], a.Inputs["greeting"]
	if a.Name != "greet" || a.Description != "says hello" || !who.Required || who.Default != nil || who.Description != "whom" {
		t.Fatalf("%+v", a)
	}
	if greet.Default.Expr == nil || greet.Deprecated != "use who" || !a.Inputs["loud"].Required {
		t.Fatalf("%+v", a.Inputs)
	}
}

func TestParseNode(t *testing.T) {
	a, ds := ParseAction("action.yml", []byte(`runs: {using: Node20, main: dist/index.js, pre: p.js, post: q.js,
  pre-if: "runner.os == 'Linux'", post-if: success()}`))
	if n := a.Runs; ds.HasErrors() || n.Using != "node20" || n.Main != "dist/index.js" || n.Pre != "p.js" || n.Post != "q.js" {
		t.Fatal(ds, a.Runs)
	}
	if a.Runs.PreIf == nil || a.Runs.PostIf.Expr == nil {
		t.Fatal(a.Runs)
	}
}

func TestParseDocker(t *testing.T) {
	a, ds := ParseAction("action.yml", []byte(`runs: {using: docker, image: Dockerfile, args: ["${{ inputs.x }}", b], entrypoint: e,
  pre-entrypoint: p, post-entrypoint: q, env: {A: b}}`))
	r := a.Runs
	if ds.HasErrors() || r.Image != "Dockerfile" || len(r.Args) != 2 || r.Args[0].Expr == nil {
		t.Fatal(ds, r)
	}
	if r.Entrypoint != "e" || r.PreEntrypoint != "p" || r.PostEntrypoint != "q" || r.Env["A"].Value != "b" {
		t.Fatal(r)
	}
}

func TestParseActionErrors(t *testing.T) {
	for src, want := range map[string]string{
		"":                         "empty document",
		"runs: [":                  "yaml:",
		"name: x":                  "runs.using is required",
		"runs: {using: java}":      `unknown "java" (known: composite, docker, node12, node16, node20, node24)`,
		"runs: {using: composite}": "a composite action needs steps",
		"runs: {using: composite, steps: [{run: x}]}":                                "run step needs shell",
		"runs: {using: node20}":                                                      "a node20 action needs main",
		"runs: {using: docker}":                                                      "a docker action needs image",
		"runs: {using: node20, main: m, x: 1}":                                       `runs: unknown key "x" is ignored`,
		"runs: {using: node20, main: m}\ninputs: {a: {default: '${{ secrets.X }}'}}": "secrets",
	} {
		_, ds := ParseAction("action.yml", []byte(src))
		if !strings.Contains(ds.String(), want) {
			t.Errorf("%q: want %q in\n%s", src, want, ds)
		}
	}
}

type fakeRuntime struct{}

func (fakeRuntime) Using() []string             { return []string{"wasm"} }
func (fakeRuntime) Check(Reporter, *ActionRuns) {}

// A runtime is added by registering it.
func TestRegisterActionRuntime(t *testing.T) {
	RegisterActionRuntime(fakeRuntime{})
	defer actionRuntimes.remove("wasm")
	if _, ds := ParseAction("a", []byte("runs: {using: wasm}")); len(ds) != 0 {
		t.Fatal(ds)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate runtime accepted")
		}
	}()
	RegisterActionRuntime(fakeRuntime{})
}
