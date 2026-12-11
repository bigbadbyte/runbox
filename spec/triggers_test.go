package spec

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func withOn(on string) string { return strings.Replace(minimal, "on: push", on, 1) }

func TestOnForms(t *testing.T) {
	w := mustParse(t, withOn("on: [push, workflow_dispatch]"))
	if len(w.On) != 2 || w.On[1].Event != "workflow_dispatch" || w.On[1].Config.(*Dispatch).Inputs != nil {
		t.Fatalf("%+v", w.On)
	}
	w = mustParse(t, withOn("on:\n  push:\n  pull_request_target:\n    branches-ignore: [x]"))
	if w.On[0].Config.(*RefFilter).Branches != nil || w.On[1].Config.(*RefFilter).BranchesIgnore[0].Value != "x" {
		t.Fatalf("%+v", w.On)
	}
	w = mustParse(t, withOn(`on:
  workflow_call:
    inputs: {x: {type: string, required: true}}
    outputs: {o: {value: "${{ jobs.a.outputs.v }}", description: d}}
    secrets: {token: {required: true}}`))
	call := w.On[0].Config.(*Call)
	if len(call.Inputs) != 1 || call.Outputs["o"].Value == "" || call.Secrets[0] != "token" {
		t.Fatalf("%+v", call)
	}
	_, ds := diagsOf(t, withOn("on: discussion"))
	if len(ds) != 1 || !strings.Contains(ds[0], "1:5: warning: on.discussion: runbox accepts this event but never fires it") {
		t.Fatalf("%v", ds)
	}
}

func TestTriggerErrors(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"input type":    {withOn("on: {workflow_dispatch: {inputs: {x: {type: file}}}}"), "on.workflow_dispatch.inputs.x: unknown type \"file\""},
		"choice":        {withOn("on: {workflow_dispatch: {inputs: {x: {type: choice}}}}"), "type choice needs options"},
		"input key":     {withOn("on: {workflow_dispatch: {inputs: {x: {kind: a}}}}"), "unknown key \"kind\""},
		"dispatch key":  {withOn("on: {workflow_dispatch: {input: {}}}"), "on.workflow_dispatch: unknown key \"input\""},
		"cron fields":   {withOn("on: {schedule: [{cron: '* * *'}]}"), "on.schedule.cron \"* * *\": want 5 fields"},
		"cron range":    {withOn("on: {schedule: [{cron: '61 * * * *'}]}"), "bad minute \"61\""},
		"cron empty":    {withOn("on: {schedule: []}"), "on.schedule needs at least one cron"},
		"cron none":     {withOn("on: schedule"), "1:5: error: on.schedule needs at least one cron"},
		"cron key":      {withOn("on: {schedule: [{at: x}]}"), "on.schedule[]: unknown key \"at\""},
		"push key":      {withOn("on: {push: {branch: [a]}}"), "on.push: unknown key \"branch\""},
		"push both":     {withOn("on: {push: {paths: [a], paths-ignore: [b]}}"), "a filter and its -ignore form can't be used together"},
		"push both tag": {withOn("on: {push: {tags: [a], tags-ignore: [b]}}"), "can't be used together"},
		"on list item":  {withOn("on: [[push]]"), "on: want a string, got a list"},
		"call output":   {withOn("on: {workflow_call: {outputs: {o: {val: x}}}}"), "unknown key \"val\""},
	} {
		t.Run(name, func(t *testing.T) { expectDiag(t, c.src, c.want) })
	}
}

func TestCron(t *testing.T) {
	for _, ok := range []string{"* * * * *", "*/15 0-6 1,15 JAN-mar sun", "0 0 31 12 6", "5-10/2 * * * *"} {
		if e := checkCron(ok); e != "" {
			t.Errorf("%s: %s", ok, e)
		}
	}
	for s, want := range map[string]string{
		"* * * *":     "want 5 fields",
		"*/0 * * * *": "bad minute",
		"* 24 * * *":  "bad hour",
		"* * 0 * *":   "bad day of month",
		"* * * 13 *":  "bad month",
		"* * * * 7":   "bad day of week",
		"5-1 * * * *": "bad minute",
		"* * * * x-y": "bad day of week",
	} {
		if e := checkCron(s); !strings.Contains(e, want) {
			t.Errorf("%s: %q, want %q", s, e, want)
		}
	}
}

// RFC 003 acceptance: a new trigger and a new step kind are added by
// registration only (this file), with no edit to existing files.
type webhookTrigger struct{}

func (webhookTrigger) Event() string { return "zz_webhook" }
func (webhookTrigger) Decode(d *Decoder, n *yaml.Node) any {
	return d.String(n, "on.zz_webhook").Value
}

type nixKind struct{}

func (nixKind) Name() string        { return "zz_nix" }
func (nixKind) Claims(s *Step) bool { return s.Uses != nil && strings.HasPrefix(s.Uses.Value, "nix:") }
func (nixKind) Validate(r Reporter, s *Step) {
	if s.Uses.Value == "nix:" {
		r.Errorf(s.Uses.At, "nix: needs a flake")
	}
}

func TestRegisterNewKinds(t *testing.T) {
	RegisterTrigger(webhookTrigger{})
	RegisterStepKind(nixKind{})
	defer func() { // keep the registries as they were for other tests
		triggers.remove("zz_webhook")
		stepKinds.remove("zz_nix")
	}()
	if !strings.Contains(strings.Join(Triggers(), ","), "zz_webhook") || !strings.Contains(strings.Join(StepKinds(), ","), "zz_nix") {
		t.Fatal(Triggers(), StepKinds())
	}
	src := strings.Replace(withOn("on: {zz_webhook: hook-1}"), "- run: echo", "- uses: \"nix:.#build\"", 1)
	w, ds := Parse("w.yml", []byte(src))
	if len(ds) != 0 || w.On[0].Config != "hook-1" || !w.On[0].Known {
		t.Fatalf("%s %+v", ds, w.On)
	}
	if k := w.Job("a").Steps[0].Kind; k != "zz_nix" {
		t.Fatalf("kind %s", k)
	}
	expectDiag(t, strings.Replace(src, "nix:.#build", "nix:", 1), "nix: needs a flake")
	assertPanics(t, func() { RegisterTrigger(webhookTrigger{}) })
	assertPanics(t, func() { RegisterStepKind(nixKind{}) })
}

func assertPanics(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("want a panic")
		}
	}()
	f()
}

type greedyKind struct{}

func (greedyKind) Name() string             { return "zz_greedy" }
func (greedyKind) Claims(*Step) bool        { return true }
func (greedyKind) Validate(Reporter, *Step) {}

func TestStepKindConflictAndUnclaimed(t *testing.T) {
	expectDiag(t, strings.Replace(minimal, "- run: echo", "- uses: \"nix:x\"", 1), "6:15: error: uses: no step kind handles \"nix:x\"")
	RegisterStepKind(greedyKind{})
	defer stepKinds.remove("zz_greedy")
	expectDiag(t, minimal, "step: claimed by several kinds (run, zz_greedy)")
}
