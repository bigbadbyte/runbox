package spec

import (
	"strings"
	"testing"
)

// RFC 007: release, issues, issue_comment, merge_group and workflow_run
// decode their filters.
func TestActivityTriggers(t *testing.T) {
	w := mustParse(t, withOn(`on:
  release: {types: [published]}
  issues:
  issue_comment: {types: created}
  merge_group:
  workflow_run: {workflows: [ci], types: [completed], branches: [main]}`))
	if len(w.On) != 5 {
		t.Fatalf("%+v", w.On)
	}
	for _, tr := range w.On {
		if !tr.Known {
			t.Fatal(tr.Event, "not known")
		}
	}
	if a := w.On[0].Config.(*Activity); len(a.Types) != 1 || a.Types[0].Value != "published" {
		t.Fatalf("%+v", a)
	}
	if a := w.On[1].Config.(*Activity); a.Types != nil {
		t.Fatalf("%+v", a)
	}
	if a := w.On[2].Config.(*Activity); a.Types[0].Value != "created" {
		t.Fatalf("%+v", a)
	}
	if a := w.On[4].Config.(*Activity); a.Workflows[0].Value != "ci" || a.Branches[0].Value != "main" || a.Types[0].Value != "completed" {
		t.Fatalf("%+v", a)
	}
}

func TestActivityTriggerErrors(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"unknown type": {withOn("on: {release: {types: [shipped]}}"), "warning: on.release.types: \"shipped\" never fires (known: published"},
		"unknown key":  {withOn("on: {issues: {branches: [main]}}"), "on.issues: unknown key \"branches\""},
		"no workflows": {withOn("on: {workflow_run: {types: [completed]}}"), "on.workflow_run needs workflows"},
		"bare":         {withOn("on: workflow_run"), "1:5: error: on.workflow_run needs workflows"},
		"both":         {withOn("on: {workflow_run: {workflows: [a], branches: [x], branches-ignore: [y]}}"), "can't be used together"},
	} {
		t.Run(name, func(t *testing.T) { expectDiag(t, c.src, c.want) })
	}
}

func TestActivitySchema(t *testing.T) {
	s := activityTrigger{event: "workflow_run", types: []string{"completed"}, runs: true}.Schema()
	if !strings.Contains(strings.Join(s["required"].([]string), ","), "workflows") {
		t.Fatal(s)
	}
}
