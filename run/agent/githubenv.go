package agent

import (
	"encoding/json"
	"fmt"
	"strings"
)

// githubVars are the github context keys GitHub's runner also sets as
// GITHUB_<KEY> variables (its "default environment variables"); actions
// read them there.
var githubVars = []string{"action_path", "action_ref", "action_repository", "actor", "actor_id", "api_url", "base_ref",
	"event_name", "graphql_url", "head_ref", "job", "ref", "ref_name", "ref_protected", "ref_type", "repository",
	"repository_id", "repository_owner", "repository_owner_id", "retention_days", "run_attempt", "run_id", "run_number",
	"server_url", "sha", "triggering_actor", "workflow", "workflow_ref", "workflow_sha"}

// githubEnv is GITHUB_<KEY> for the frame's github context values that
// are set, plus GITHUB_EVENT_PATH.
func (f *frame) githubEnv() map[string]string {
	out := map[string]string{}
	gh, _ := f.context("github").(map[string]any)
	for _, k := range githubVars {
		switch v := gh[k].(type) {
		case string:
			if v != "" {
				out["GITHUB_"+strings.ToUpper(k)] = v
			}
		case float64, bool:
			out["GITHUB_"+strings.ToUpper(k)] = fmt.Sprint(v)
		}
	}
	if f.j.eventPath != "" {
		out["GITHUB_EVENT_PATH"] = f.j.eventPath
	}
	return out
}

// writeEvent writes github.event to a file for GITHUB_EVENT_PATH.
func (j *jobRun) writeEvent() error {
	gh, _ := j.req.Contexts["github"].(map[string]any)
	ev, ok := gh["event"]
	if !ok {
		ev = map[string]any{}
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("github.event: %w", err)
	}
	p, err := j.cfg.Host.TempFile("runbox-event-*.json")
	if err != nil {
		return err
	}
	j.eventPath = p
	return j.cfg.Host.WriteFile(p, b)
}
