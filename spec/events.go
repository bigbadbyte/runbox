package spec

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// RFC 007: events filtered by activity type, as GitHub delivers them.
func init() {
	for _, t := range []activityTrigger{
		{event: "release", types: []string{"published", "unpublished", "created", "edited", "deleted", "prereleased", "released"}},
		{event: "issues", types: []string{"opened", "edited", "deleted", "transferred", "pinned", "unpinned", "closed", "reopened",
			"assigned", "unassigned", "labeled", "unlabeled", "locked", "unlocked", "milestoned", "demilestoned", "typed", "untyped"}},
		{event: "issue_comment", types: []string{"created", "edited", "deleted"}},
		{event: "merge_group", types: []string{"checks_requested"}},
		{event: "workflow_run", types: []string{"completed", "requested", "in_progress"}, runs: true},
	} {
		RegisterTrigger(t)
	}
}

// Activity is an event filtered by activity types (none: every type).
// workflow_run also names the workflows it follows and filters their head
// branches.
type Activity struct {
	Types, Workflows, Branches, BranchesIgnore []String
}

type activityTrigger struct {
	event string
	types []string // the activity types GitHub sends
	runs  bool     // workflow_run: workflows, branches, branches-ignore
}

func (t activityTrigger) Event() string { return t.event }

func (t activityTrigger) Decode(d *Decoder, n *yaml.Node) any {
	out := &Activity{}
	what := "on." + t.event
	decodeKeys(d, n, what, t.keys(what), out)
	t.checkTypes(d, what, out.Types)
	if !t.runs {
		return out
	}
	if len(out.Workflows) == 0 {
		d.Errorf(d.posOr(n), "%s needs workflows", what)
	}
	if len(out.Branches) > 0 && len(out.BranchesIgnore) > 0 {
		d.Errorf(d.posOr(n), "%s: a filter and its -ignore form can't be used together", what)
	}
	return out
}

func (t activityTrigger) keys(what string) keys[*Activity] {
	list := func(f func(*Activity) *[]String) func(*Decoder, *yaml.Node, *Activity) {
		return func(d *Decoder, v *yaml.Node, a *Activity) { *f(a) = d.Strings(v, what, true) }
	}
	ks := keys[*Activity]{"types": list(func(a *Activity) *[]String { return &a.Types })}
	if t.runs {
		ks["workflows"] = list(func(a *Activity) *[]String { return &a.Workflows })
		ks["branches"] = list(func(a *Activity) *[]String { return &a.Branches })
		ks["branches-ignore"] = list(func(a *Activity) *[]String { return &a.BranchesIgnore })
	}
	return ks
}

// checkTypes warns about types the forge never sends (they never fire).
func (t activityTrigger) checkTypes(d *Decoder, what string, types []String) {
	for _, ty := range types {
		known := false
		for _, k := range t.types {
			known = known || k == ty.Value
		}
		if !known {
			d.Warnf(ty.At, "%s.types: %q never fires (known: %s)", what, ty.Value, strings.Join(t.types, ", "))
		}
	}
}

func (t activityTrigger) Schema() map[string]any {
	props := schema{"types": schema{"description": "activity types (none: every type): " + strings.Join(t.types, ", "),
		"$ref": "#/$defs/stringOrList"}}
	if t.runs {
		for _, k := range []string{"workflows", "branches", "branches-ignore"} {
			props[k] = ref("stringOrList")
		}
		return object(props, "workflows")
	}
	return object(props)
}
