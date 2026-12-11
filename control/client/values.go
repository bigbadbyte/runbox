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

// Values is a store, globally or in one scope (kind:name, e.g. workflow:ci;
// "": the global values).
type Values struct {
	Store Store
	Scope string
}

func (v Values) path(name string) string {
	p := "/api/v1/" + string(v.Store)
	if name != "" {
		p += "/" + url.PathEscape(name)
	}
	if v.Scope != "" {
		p += "?" + url.Values{"scope": {v.Scope}}.Encode()
	}
	return p
}

// SetValue sets a variable or a secret.
func (c *Client) SetValue(ctx context.Context, v Values, name, value string) error {
	return c.json(ctx, "PUT "+v.path(name), api.ValueRequest{Value: value}, &api.Ack{})
}

// DeleteValue deletes a variable or a secret.
func (c *Client) DeleteValue(ctx context.Context, v Values, name string) error {
	return c.json(ctx, "DELETE "+v.path(name), nil, &api.Ack{})
}

// Vars lists the variables (of scope; "": the global ones) with their values.
func (c *Client) Vars(ctx context.Context, scope string) (map[string]string, error) {
	var out api.VarsJSON
	err := c.json(ctx, "GET "+Values{Vars, scope}.path(""), nil, &out)
	return out.Vars, err
}

// SecretNames lists the secrets' names (of scope; "": the global ones).
func (c *Client) SecretNames(ctx context.Context, scope string) ([]string, error) {
	var out api.NamesJSON
	err := c.json(ctx, "GET "+Values{Secrets, scope}.path(""), nil, &out)
	return out.Names, err
}
