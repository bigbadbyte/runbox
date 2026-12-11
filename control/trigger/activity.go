package trigger

import "github.com/bigbadbyte/runbox/spec"

// RFC 007: events filtered by activity type (spec.Activity).
func init() {
	for _, e := range []string{"release", "issues", "issue_comment", "merge_group", "workflow_run"} {
		RegisterFilter(e, activityFilter)
	}
}

// activityFilter: the action is one of types (none: any); workflow_run
// also needs one of the named workflows and its head branch filter.
func activityFilter(config any, e Event) bool {
	a, _ := config.(*spec.Activity)
	if a == nil {
		a = &spec.Activity{}
	}
	if !actionMatches(values(a.Types), nil, e.Action) {
		return false
	}
	if len(a.Workflows) > 0 && !matchAny(values(a.Workflows), e.Workflow) {
		return false
	}
	if len(a.Branches)+len(a.BranchesIgnore) == 0 {
		return true
	}
	return listMatches(values(a.Branches), values(a.BranchesIgnore), e.HeadBranch)
}
