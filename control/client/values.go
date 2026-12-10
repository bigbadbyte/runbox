package client

import (
	"context"
	"net/url"

	"github.com/bigbadbyte/runbox/control/api"
)

// Store names a server's value store: variables or secrets.
type Store string

const (
	Vars    Store = "vars"    // scopes vars:read, vars:write
	Secrets Store = "secrets" // scope secrets:write; values never come back
)

// SetValue sets a variable or a secret.
func (c *Client) SetValue(ctx context.Context, st Store, name, value string) error {
	return c.json(ctx, "PUT /api/v1/"+string(st)+"/"+url.PathEscape(name), api.ValueRequest{Value: value}, &api.Ack{})
}

// DeleteValue deletes a variable or a secret.
func (c *Client) DeleteValue(ctx context.Context, st Store, name string) error {
	return c.json(ctx, "DELETE /api/v1/"+string(st)+"/"+url.PathEscape(name), nil, &api.Ack{})
}

// Vars lists the variables with their values.
func (c *Client) Vars(ctx context.Context) (map[string]string, error) {
	var out api.VarsJSON
	err := c.json(ctx, "GET /api/v1/vars", nil, &out)
	return out.Vars, err
}

// SecretNames lists the secrets' names.
func (c *Client) SecretNames(ctx context.Context) ([]string, error) {
	var out api.NamesJSON
	err := c.json(ctx, "GET /api/v1/secrets", nil, &out)
	return out.Names, err
}
