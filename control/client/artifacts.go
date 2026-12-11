package client

import (
	"context"
	"io"
	"net/url"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/sched"
)

// The artifact calls (RFC 009 slice 7): a worker stores and reads its
// leased run's artifacts; a reader lists and downloads any run's.

// PutArtifact stores r as the leased run's artifact name.
func (c *Client) PutArtifact(ctx context.Context, l sched.Lease, name string, r io.Reader) error {
	resp, err := c.send(ctx, "PUT /api/v1/worker/artifacts/"+url.PathEscape(name)+"?"+api.LeaseQuery(l), "application/octet-stream", r)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// LeaseArtifact opens the leased run's artifact name.
func (c *Client) LeaseArtifact(ctx context.Context, l sched.Lease, name string) (io.ReadCloser, error) {
	return c.body(ctx, "GET /api/v1/worker/artifacts/"+url.PathEscape(name)+"?"+api.LeaseQuery(l))
}

// LeaseArtifacts names the leased run's artifacts.
func (c *Client) LeaseArtifacts(ctx context.Context, l sched.Lease) ([]string, error) {
	var out api.ArtifactList
	err := c.json(ctx, "GET /api/v1/worker/artifacts?"+api.LeaseQuery(l), nil, &out)
	return out.Artifacts, err
}

// Artifacts names a run's artifacts.
func (c *Client) Artifacts(ctx context.Context, run string) ([]string, error) {
	var out api.ArtifactList
	err := c.json(ctx, "GET /api/v1/runs/"+url.PathEscape(run)+"/artifacts", nil, &out)
	return out.Artifacts, err
}

// Artifact opens a run's artifact name.
func (c *Client) Artifact(ctx context.Context, run, name string) (io.ReadCloser, error) {
	return c.body(ctx, "GET /api/v1/runs/"+url.PathEscape(run)+"/artifacts/"+url.PathEscape(name))
}

func (c *Client) body(ctx context.Context, call string) (io.ReadCloser, error) {
	resp, err := c.send(ctx, call, "", nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
