package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/spec"
)

// fakeSource serves actions under /acts/<owner>/<repo>@<version> of a
// fakeHost.
type fakeSource struct{ err error }

func (s fakeSource) Fetch(_ context.Context, r actions.Ref) (actions.Fetched, error) {
	if s.err != nil {
		return actions.Fetched{}, s.err
	}
	return actions.Fetched{Dir: "/acts/" + r.Owner + "/" + r.Repo + "@" + r.Version + "/" + r.Path, Commit: "c0"}, nil
}

const greetAction = `name: greet
inputs:
  who: {required: true}
  greeting: {default: "hi ${{ github.ref }}"}
  old: {deprecationMessage: gone}
  need: {required: true}
outputs:
  said: {value: "${{ steps.say.outputs.text }}"}
  path: {value: "${{ github.action_path }}"}
runs:
  using: composite
  steps:
    - id: say
      shell: bash
      run: say ${{ inputs.greeting }} ${{ inputs.who }} ${{ env.OUTER }}
    - shell: bash
      run: never
      if: failure()
    - uses: ./local
`

const localAction = `runs:
  using: composite
  steps:
    - {shell: sh, run: local-step, env: {L: "${{ inputs.x }}"}}
inputs: {x: {default: dx}}
bogus: 1
`

const useGreet = `on: push
jobs:
  a:
    runs-on: x
    outputs: {said: "${{ steps.g.outputs.said }}"}
    steps:
      - id: g
        uses: o/greet@v1
        env: {OUTER: out}
        with: {WHO: bob, old: x, extra: y}
      - run: after ${{ steps.g.outputs.said }} ${{ steps.g.outputs.path }}
`

func actionHost() *fakeHost {
	h := newHost()
	h.files["/acts/o/greet@v1/action.yml"] = greetAction
	h.files["/w/local/action.yaml"] = localAction
	return h
}

func TestCompositeAction(t *testing.T) {
	h := actionHost()
	var local Proc
	h.scripts["say hi main bob out"] = func(_ context.Context, p Proc, h *fakeHost) (int, error) {
		say(p.Stdout, "said it")
		h.appendTo(p, "GITHUB_OUTPUT", "text=hi bob\n")
		return 0, nil
	}
	h.scripts["local-step"] = func(_ context.Context, p Proc, _ *fakeHost) (int, error) { local = p; return 0, nil }
	h.scripts["after hi bob /acts/o/greet@v1/"] = ok()
	res, rec := runWorkflow(t, context.Background(), useGreet, h, Config{Actions: fakeSource{}})
	if res.Conclusion != Success || res.Outputs["said"] != "hi bob" || rec.ends() != "success/success success/success" {
		t.Fatalf("%+v %s %+v", res, rec.ends(), rec.events)
	}
	if envOf(local, "L") != "dx" || envOf(local, "OUTER") != "out" || envOf(local, "GITHUB_ACTION_PATH") != "/w/local" {
		t.Fatalf("%+v", local.Env)
	}
	checkCompositeEvents(t, rec)
}

func checkCompositeEvents(t *testing.T, rec *recorder) {
	t.Helper()
	var logs []string
	for _, e := range rec.of(EvLog) {
		if e.Step != 1 {
			t.Fatalf("nested log on step %d: %+v", e.Step, e)
		}
		logs = append(logs, e.Text)
	}
	if got := strings.Join(logs, "|"); !strings.Contains(got, "said it") || !strings.Contains(got, "▶ Run never") {
		t.Fatal(got)
	}
	var warns []string
	for _, e := range rec.of(EvAnnot) {
		warns = append(warns, e.Text)
	}
	w := strings.Join(warns, "|")
	for _, want := range []string{"required and not supplied: need", "'old' has been deprecated with message: gone",
		"Unexpected input(s) 'extra'", `unknown key "bogus"`} {
		if !strings.Contains(w, want) {
			t.Errorf("no %q in %s", want, w)
		}
	}
	if o := rec.of(EvOutput); len(o) != 2 || o[0].Key != "path" || o[1].Key != "said" || len(rec.of(EvStepStart)) != 2 {
		t.Fatalf("%+v", o)
	}
}

const failing = `name: f
runs:
  using: composite
  steps:
    - {shell: bash, run: soft, continue-on-error: true}
    - {id: hard, shell: bash, run: hard}
    - {shell: bash, run: skipped}
    - {shell: bash, run: cleanup, if: "always()"}
    - {shell: bash, run: "status ${{ steps.hard.outcome }}", if: "failure()"}
`

func TestCompositeFailure(t *testing.T) {
	h := newHost()
	h.files["/w/f/action.yml"] = failing
	var ran []string
	for _, s := range []string{"soft", "hard", "cleanup", "status failure"} {
		code := map[string]int{"soft": 1, "hard": 7}[s]
		h.scripts[s] = func(context.Context, Proc, *fakeHost) (int, error) { ran = append(ran, s); return code, nil }
	}
	src := "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: ./f\n      - {run: later, if: always()}\n"
	h.scripts["later"] = ok()
	res, rec := runWorkflow(t, context.Background(), src, h, Config{})
	if res.Conclusion != Failure || res.ExitCode != 7 || rec.ends() != "failure/failure success/success" {
		t.Fatalf("%+v %s", res, rec.ends())
	}
	if strings.Join(ran, ",") != "soft,hard,cleanup,status failure" {
		t.Fatal(ran)
	}
}

func TestActionErrors(t *testing.T) {
	for name, c := range map[string]struct {
		uses, with string
		files      map[string]string
		src        actions.Source
		want       string
	}{
		"no source":    {uses: "o/greet@v1", want: "no action source"},
		"fetch":        {uses: "o/greet@v1", src: fakeSource{err: errBoom}, want: "boom"},
		"no metadata":  {uses: "./none", want: "no action.yml or action.yaml"},
		"wasm":         {uses: "./n", files: map[string]string{"/w/n/action.yml": "runs: {using: wasm}"}, want: `using "wasm" are not run`},
		"with":         {uses: "./n", with: "{a: \"${{ fromJSON('{') }}\"}", files: compositeOf("x"), want: "with:"},
		"default":      {uses: "./n", files: compositeOf("x", "inputs: {a: {default: \"${{ fromJSON('{') }}\"}}"), want: "inputs.a: default"},
		"output":       {uses: "./n", files: compositeOf("x", "outputs: {o: {value: \"${{ fromJSON('{') }}\"}}"), want: "outputs.o"},
		"recursive":    {uses: "./n", files: compositeOfUses("./n"), want: "nested deeper than 10"},
		"bad metadata": {uses: "./n", files: map[string]string{"/w/n/action.yml": "runs: {using: java}"}, want: "unknown \"java\""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost()
			h.scripts["x"] = ok()
			for k, v := range c.files {
				h.files[k] = v
			}
			src := "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: " + c.uses + "\n"
			if c.with != "" {
				src += "        with: " + c.with + "\n"
			}
			res, rec := runWorkflow(t, context.Background(), src, h, Config{Actions: c.src})
			if res.Conclusion != Failure || !strings.Contains(annots(rec), c.want) {
				t.Fatalf("%+v %s", res, annots(rec))
			}
		})
	}
}

func compositeOf(run string, extra ...string) map[string]string {
	return map[string]string{"/w/n/action.yml": "runs: {using: composite, steps: [{shell: sh, run: " + run + "}]}\n" + strings.Join(extra, "\n")}
}

func compositeOfUses(uses string) map[string]string {
	return map[string]string{"/w/n/action.yml": "runs: {using: composite, steps: [{uses: " + uses + "}]}\n"}
}

func annots(rec *recorder) string {
	var out []string
	for _, e := range rec.of(EvAnnot) {
		out = append(out, e.Text)
	}
	return strings.Join(out, "|")
}

type wasmRuntime struct{}

func (wasmRuntime) Using() []string                       { return []string{"wasm"} }
func (wasmRuntime) Check(spec.Reporter, *spec.ActionRuns) {}

func init() { spec.RegisterActionRuntime(wasmRuntime{}) } // parsed, but the agent has no runner

func TestUnknownStepKind(t *testing.T) {
	w := mustParse(t, "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: x}]\n")
	w.Jobs[0].Steps[0].Kind = "wasm"
	rec := &recorder{}
	res := Run(context.Background(), Config{Host: newHost(), Sink: rec, Workdir: "/w"}, Request{Workflow: w, Job: w.Jobs[0]})
	if res.Conclusion != Failure || !strings.Contains(annots(rec), `kind "wasm"`) {
		t.Fatal(annots(rec))
	}
}

func TestRegisterUsingTwice(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("want panic")
		}
	}()
	registerUsing(runComposite, "composite")
}

func TestLookupFold(t *testing.T) {
	if v, ok := lookupFold(map[string]string{"A": "1"}, "a"); !ok || v != "1" {
		t.Fatal(v)
	}
	if _, ok := lookupFold(map[string]string{}, "a"); ok {
		t.Fatal("found")
	}
}

func TestConfigMask(t *testing.T) {
	h := newHost()
	h.scripts["leak"] = ok("tok-value-x")
	_, rec := runWorkflow(t, context.Background(), "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: leak}]\n", h,
		Config{Mask: []string{"tok-value-x"}})
	if l := rec.of(EvLog); len(l) != 1 || l[0].Text != Mask {
		t.Fatalf("%+v", l)
	}
}
