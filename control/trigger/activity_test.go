package trigger

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func wfOn(on string) string {
	return "on:\n" + on + "\njobs:\n  a: {runs-on: x, steps: [{run: \"true\"}]}\n"
}

// RFC 007 acceptance: each new event, against a recorded GitHub delivery
// (testdata/github), fires the workflows whose filters match it and no
// others.
func TestDeliverActivityEvents(t *testing.T) {
	reg := registry(t, map[string]string{
		"rel":           wfOn("  release: {types: [published]}"),
		"rel-draft":     wfOn("  release: {types: [created]}"),
		"triage":        wfOn("  issues: {types: [opened, labeled]}"),
		"triage-closed": wfOn("  issues: {types: [closed]}"),
		"chatops":       wfOn("  issue_comment:"),
		"queue":         wfOn("  merge_group:"),
		"after-build":   wfOn("  workflow_run: {workflows: [Build], types: [completed], branches: [feature]}"),
		"after-lint":    wfOn("  workflow_run: {workflows: [Lint]}"),
		"after-main":    wfOn("  workflow_run: {workflows: [Build], branches: [main]}"),
		"push":          onPush,
	})
	for event, want := range map[string]string{
		"release":       "rel",
		"issues":        "triage",
		"issue_comment": "chatops",
		"merge_group":   "queue",
		"workflow_run":  "after-build",
	} {
		sub := &fakeSubmit{}
		w := Webhooks{Hooks: StaticHooks{"gh": {Forge: "github", Secret: "s"}}, Registry: reg, Submit: sub}
		body, err := os.ReadFile(filepath.Join("testdata", "github", event+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Deliver(bg, "github", delivery(event, "d-"+event, "s", string(body)), body); err != nil {
			t.Fatal(event, err)
		}
		var got []string
		for _, f := range sub.fires {
			got = append(got, f.Workflow)
			if f.Event != event || f.Untrusted || f.Payload["repository"] != "o/r" {
				t.Errorf("%s: %+v", event, f)
			}
		}
		sort.Strings(got)
		if strings.Join(got, ",") != want {
			t.Errorf("%s fired %v, want %s", event, got, want)
		}
	}
}

// The github context of each event: ref (and sha) as GitHub sets them.
func TestParseActivityRefs(t *testing.T) {
	for event, want := range map[string]string{
		"release":       "refs/tags/v1.2.0",
		"issues":        "refs/heads/main",
		"issue_comment": "refs/heads/trunk",
		"merge_group":   "refs/heads/gh-readonly-queue/main/pr-7-0d1a8a1b",
		"workflow_run":  "refs/heads/main",
	} {
		body, _ := os.ReadFile(filepath.Join("testdata", "github", event+".json"))
		es, err := GitHub{}.Parse(delivery(event, "d", "s", string(body)), body)
		if err != nil || len(es) != 1 || es[0].Payload["ref"] != want || es[0].Ref != want {
			t.Errorf("%s: %+v %v", event, es, err)
		}
	}
	body, _ := os.ReadFile(filepath.Join("testdata", "github", "merge_group.json"))
	es, _ := GitHub{}.Parse(delivery("merge_group", "d", "s", string(body)), body)
	if es[0].Payload["sha"] != "ec26c3e57ca3a959ca5aad62de7213c562f8c821" || es[0].Payload["base_ref"] != "refs/heads/main" {
		t.Fatalf("%+v", es[0].Payload)
	}
	if es, _ := (GitHub{}).Parse(delivery("issues", "d", "s", "{}"), []byte("{}")); len(es) != 1 || es[0].Ref != "" {
		t.Fatalf("no default branch: %+v", es)
	}
}

// A delivery without its object is refused.
func TestParseActivityMissing(t *testing.T) {
	for _, event := range []string{"release", "merge_group", "workflow_run"} {
		if _, err := (GitHub{}).Parse(delivery(event, "d", "s", "{}"), []byte("{}")); err == nil || !strings.Contains(err.Error(), "without "+event) {
			t.Errorf("%s: %v", event, err)
		}
	}
}
