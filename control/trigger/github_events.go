package trigger

import "fmt"

// ghActivity is what the RFC 007 deliveries add to ghDelivery.
type ghActivity struct {
	Release *struct {
		TagName string `json:"tag_name"`
	} `json:"release"`
	MergeGroup *struct {
		HeadSHA string `json:"head_sha"`
		HeadRef string `json:"head_ref"`
		BaseRef string `json:"base_ref"`
	} `json:"merge_group"`
	WorkflowRun *struct {
		Name       string `json:"name"`
		HeadBranch string `json:"head_branch"`
		HeadSHA    string `json:"head_sha"`
	} `json:"workflow_run"`
}

// ghRelease: GitHub runs it at the release's tag.
func ghRelease(d *ghDelivery, e Event) ([]Event, error) {
	if d.Release == nil {
		return nil, fmt.Errorf("github release delivery without release")
	}
	e.Ref = "refs/tags/" + d.Release.TagName
	e.Payload["ref"] = e.Ref
	return []Event{e}, nil
}

// ghDefaultBranch: issues, issue_comment (and workflow_run) run the
// default branch's workflow; a comment on a fork's pull request is no
// fork run (as on GitHub: the base repository's workflow, with secrets).
func ghDefaultBranch(d *ghDelivery, e Event) ([]Event, error) {
	if b := d.Repository.DefaultBranch; b != "" {
		e.Ref = "refs/heads/" + b
		e.Payload["ref"] = e.Ref
	}
	return []Event{e}, nil
}

// ghMergeGroup: the queue's temporary branch and commit.
func ghMergeGroup(d *ghDelivery, e Event) ([]Event, error) {
	mg := d.MergeGroup
	if mg == nil {
		return nil, fmt.Errorf("github merge_group delivery without merge_group")
	}
	e.Ref = mg.HeadRef
	e.Payload["ref"], e.Payload["sha"], e.Payload["base_ref"] = mg.HeadRef, mg.HeadSHA, mg.BaseRef
	return []Event{e}, nil
}

// ghWorkflowRun: another workflow (on the forge) was requested or ended.
func ghWorkflowRun(d *ghDelivery, e Event) ([]Event, error) {
	wr := d.WorkflowRun
	if wr == nil {
		return nil, fmt.Errorf("github workflow_run delivery without workflow_run")
	}
	e.Workflow, e.HeadBranch = wr.Name, wr.HeadBranch
	return ghDefaultBranch(d, e)
}
