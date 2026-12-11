package client

import (
	"context"
	"net/url"

	"github.com/bigbadbyte/runbox/control/api"
)

// The management calls (scope admin, RFC 009 slice 8).

// Pools lists the pools and their registered runners.
func (c *Client) Pools(ctx context.Context) ([]api.PoolJSON, error) {
	var out api.PoolList
	err := c.json(ctx, "GET /api/v1/admin/pools", nil, &out)
	return out.Pools, err
}

// RevokeRunner revokes runner id of pool.
func (c *Client) RevokeRunner(ctx context.Context, pool, id string) error {
	return c.json(ctx, "DELETE /api/v1/admin/pools/"+url.PathEscape(pool)+"/runners/"+url.PathEscape(id), nil, &api.Ack{})
}

// Workers lists the live leases: which worker runs what.
func (c *Client) Workers(ctx context.Context) ([]api.WorkerLease, error) {
	var out api.WorkerList
	err := c.json(ctx, "GET /api/v1/admin/workers", nil, &out)
	return out.Leases, err
}

// Tokens lists the API tokens' names and scopes.
func (c *Client) Tokens(ctx context.Context) ([]api.TokenInfo, error) {
	var out api.TokenList
	err := c.json(ctx, "GET /api/v1/admin/tokens", nil, &out)
	return out.Tokens, err
}

// IssueToken makes a token named name with scopes; it is shown only now.
func (c *Client) IssueToken(ctx context.Context, name string, scopes []api.Scope) (string, error) {
	var out api.TokenReply
	err := c.json(ctx, "POST /api/v1/admin/tokens", api.TokenRequest{Name: name, Scopes: scopes}, &out)
	return out.Token, err
}

// RevokeToken drops the token named name.
func (c *Client) RevokeToken(ctx context.Context, name string) error {
	return c.json(ctx, "DELETE /api/v1/admin/tokens/"+url.PathEscape(name), nil, &api.Ack{})
}
