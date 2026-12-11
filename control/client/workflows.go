package client

import (
	"context"
	"net/url"

	"github.com/bigbadbyte/runbox/control/api"
)

// PushWorkflow stores source as a version of the named workflow (New:
// the version wasn't there yet).
func (c *Client) PushWorkflow(ctx context.Context, name, source string) (api.WorkflowJSON, error) {
	var out api.WorkflowJSON
	return out, c.json(ctx, "PUT /api/v1/workflows/"+url.PathEscape(name), api.WorkflowRequest{Source: source}, &out)
}

// Workflows lists a workflow's versions ("": every workflow's), newest first.
func (c *Client) Workflows(ctx context.Context, name string) ([]api.WorkflowJSON, error) {
	q := ""
	if name != "" {
		q = "?" + url.Values{"name": {name}}.Encode()
	}
	var out api.WorkflowList
	err := c.json(ctx, "GET /api/v1/workflows"+q, nil, &out)
	return out.Workflows, err
}

// Workflow reads a workflow version with its source ("": the newest).
func (c *Client) Workflow(ctx context.Context, name, version string) (api.WorkflowJSON, error) {
	q := ""
	if version != "" {
		q = "?" + url.Values{"version": {version}}.Encode()
	}
	var out api.WorkflowJSON
	return out, c.json(ctx, "GET /api/v1/workflows/"+url.PathEscape(name)+q, nil, &out)
}
