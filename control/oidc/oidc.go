// Package oidc is an api.Auth for OpenID Connect ID tokens (RFC 009 slice
// 7, QUESTIONS.md Q36): a bearer JWT signed with one of the issuer's
// published keys (JWKS), issued by the configured issuer for the
// configured audience and not expired, gets the scopes its claims match.
// Static API tokens keep working beside it (api.Chain).
package oidc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
)

// Rule grants Scopes to tokens whose Claim is Value, or a list holding it
// (e.g. groups).
type Rule struct {
	Claim  string      `json:"claim"`
	Value  string      `json:"value"`
	Scopes []api.Scope `json:"scopes"`
}

// Config is an -oidc file.
type Config struct {
	Issuer   string `json:"issuer"`
	Audience string `json:"audience"`
	// JWKSURL is where the issuer's keys are ("": its discovery document's jwks_uri).
	JWKSURL string `json:"jwks_url,omitempty"`
	// NameClaim names the principal ("": sub); its name is "oidc:<value>".
	NameClaim string `json:"name_claim,omitempty"`
	Rules     []Rule `json:"rules"`
}

// ReadConfig reads and checks a JSON config; known tells the scopes a
// rule may grant.
func ReadConfig(b []byte, known func(api.Scope) bool) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("oidc config: %w", err)
	}
	return c, c.check(known)
}

func (c Config) check(known func(api.Scope) bool) error {
	if err := secureURL(c.Issuer); err != nil {
		return fmt.Errorf("oidc config: issuer: %w", err)
	}
	if c.JWKSURL != "" {
		if err := secureURL(c.JWKSURL); err != nil {
			return fmt.Errorf("oidc config: jwks_url: %w", err)
		}
	}
	if c.Audience == "" || len(c.Rules) == 0 {
		return errors.New("oidc config: audience and rules are required")
	}
	for i, r := range c.Rules {
		if r.Claim == "" || len(r.Scopes) == 0 {
			return fmt.Errorf("oidc config: rule %d: want a claim and scopes", i+1)
		}
		for _, s := range r.Scopes {
			if !known(s) {
				return fmt.Errorf("oidc config: rule %d: unknown scope %q", i+1, s)
			}
		}
	}
	return nil
}

// secureURL wants https (keys fetched in plain text could be swapped on
// the way); plain http only to this host.
func secureURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%q is not a URL", s)
	}
	if u.Scheme == "https" || (u.Scheme == "http" && loopback(u.Hostname())) {
		return nil
	}
	return fmt.Errorf("%q: want https (http only on loopback)", s)
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// Verifier authenticates "Authorization: Bearer <ID token>".
type Verifier struct {
	Config
	Keys Keys             // the issuer's public keys
	Now  func() time.Time // nil: time.Now
}

// New is a Verifier fetching the issuer's keys over hc (nil: a default client).
func New(c Config, hc *http.Client) *Verifier {
	return &Verifier{Config: c, Keys: &Remote{Issuer: c.Issuer, URL: c.JWKSURL, HTTP: hc}}
}

// skew is the clock difference allowed between the issuer and runbox.
const skew = time.Minute

func (v *Verifier) Authenticate(r *http.Request) (api.Principal, error) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || strings.Count(tok, ".") != 2 {
		return api.Principal{}, api.ErrUnauthenticated
	}
	claims, err := v.Verify(r.Context(), tok)
	if err != nil {
		return api.Principal{}, fmt.Errorf("%w: %v", api.ErrUnauthenticated, err)
	}
	return v.principal(claims)
}

// Verify checks tok's signature and claims and returns its claims.
func (v *Verifier) Verify(ctx context.Context, tok string) (Claims, error) {
	t, err := parse(tok)
	if err != nil {
		return nil, err
	}
	check, ok := algs[t.header.Alg]
	if !ok {
		return nil, fmt.Errorf("oidc: algorithm %q not accepted", t.header.Alg)
	}
	key, err := v.Keys.Key(ctx, t.header.Kid)
	if err != nil {
		return nil, err
	}
	if err := check(key, t.signed, t.sig); err != nil {
		return nil, err
	}
	return t.claims, v.checkClaims(t.claims)
}

var errClaims = errors.New("oidc: token not valid here")

func (v *Verifier) checkClaims(c Claims) error {
	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	if iss, _ := c["iss"].(string); iss != v.Issuer {
		return fmt.Errorf("%w: issuer %q", errClaims, iss)
	}
	if !has(c["aud"], v.Audience) {
		return fmt.Errorf("%w: audience", errClaims)
	}
	exp, ok := c["exp"].(float64)
	if !ok || now.Add(-skew).After(unix(exp)) {
		return fmt.Errorf("%w: expired", errClaims)
	}
	if nbf, ok := c["nbf"].(float64); ok && now.Add(skew).Before(unix(nbf)) {
		return fmt.Errorf("%w: not valid yet", errClaims)
	}
	return nil
}

func unix(sec float64) time.Time { return time.Unix(int64(sec), 0) }

// has: claim is want, or a list holding it.
func has(claim any, want string) bool {
	switch c := claim.(type) {
	case string:
		return c == want
	case []any:
		for _, x := range c {
			if s, _ := x.(string); s == want {
				return true
			}
		}
	}
	return false
}

// principal is the token's name with the scopes of every rule it matches
// (none: the token authenticates but may do nothing).
func (v *Verifier) principal(c Claims) (api.Principal, error) {
	nameClaim := v.NameClaim
	if nameClaim == "" {
		nameClaim = "sub"
	}
	name, _ := c[nameClaim].(string)
	if name == "" {
		return api.Principal{}, fmt.Errorf("%w: no %s claim", api.ErrUnauthenticated, nameClaim)
	}
	p := api.Principal{Name: "oidc:" + name}
	for _, r := range v.Rules {
		if has(c[r.Claim], r.Value) {
			p.Scopes = append(p.Scopes, r.Scopes...)
		}
	}
	return p, nil
}
