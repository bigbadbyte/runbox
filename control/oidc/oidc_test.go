package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
)

var (
	bg      = context.Background()
	t0      = time.Unix(1_800_000_000, 0)
	rsaPriv = mustRSA()
	ecPriv  = mustEC()
)

func mustRSA() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

func mustEC() *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// sign makes a compact JWS of claims with alg and kid.
func sign(t *testing.T, alg, kid string, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]string{"alg": alg, "kid": kid, "typ": "JWT"})
	c, _ := json.Marshal(claims)
	signed := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(signed))
	var sig []byte
	switch alg {
	case "RS256":
		sig, _ = rsa.SignPKCS1v15(rand.Reader, rsaPriv, crypto.SHA256, sum[:])
	case "ES256":
		r, s, _ := ecdsa.Sign(rand.Reader, ecPriv, sum[:])
		sig = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	default:
		sig = []byte("x")
	}
	return signed + "." + b64(sig)
}

// issuer is a fake OIDC issuer: discovery plus a JWKS with an RSA key
// ("r1") and an EC key ("e1"). hits counts JWKS fetches.
type issuer struct {
	url  string
	hits atomic.Int32
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	is := &issuer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": is.url, "jwks_uri": is.url + "/keys"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		is.hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "RSA", "kid": "r1", "use": "sig", "n": b64(rsaPriv.N.Bytes()), "e": b64(big.NewInt(int64(rsaPriv.E)).Bytes())},
			{"kty": "EC", "kid": "e1", "crv": "P-256", "x": b64(ecPriv.X.FillBytes(make([]byte, 32))), "y": b64(ecPriv.Y.FillBytes(make([]byte, 32)))},
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	is.url = srv.URL
	return is
}

func (is *issuer) verifier() *Verifier {
	v := New(Config{Issuer: is.url, Audience: "runbox", Rules: []Rule{
		{Claim: "groups", Value: "ci-admins", Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}},
		{Claim: "email", Value: "ops@example.com", Scopes: []api.Scope{api.ScopeVarsRead}},
	}}, nil)
	v.Now = func() time.Time { return t0 }
	v.Keys.(*Remote).Now = v.Now
	return v
}

func (is *issuer) claims() map[string]any {
	return map[string]any{"iss": is.url, "aud": "runbox", "sub": "alice", "exp": t0.Add(time.Hour).Unix(),
		"groups": []string{"dev", "ci-admins"}, "email": "ops@example.com"}
}

func authenticate(v *Verifier, tok string) (api.Principal, error) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	return v.Authenticate(req)
}

// A valid token, RSA or EC, gets the scopes of every rule it matches.
func TestAuthenticate(t *testing.T) {
	is := newIssuer(t)
	v := is.verifier()
	for _, alg := range [][2]string{{"RS256", "r1"}, {"ES256", "e1"}} {
		p, err := authenticate(v, sign(t, alg[0], alg[1], is.claims()))
		if err != nil || p.Name != "oidc:alice" || !slices.Equal(p.Scopes, []api.Scope{api.ScopeRead, api.ScopeWrite, api.ScopeVarsRead}) {
			t.Fatal(alg, p, err)
		}
	}
	c := is.claims()
	c["aud"], c["groups"], c["email"], c["nbf"] = []string{"other", "runbox"}, "dev", "x", t0.Unix()
	if p, err := authenticate(v, sign(t, "RS256", "r1", c)); err != nil || len(p.Scopes) != 0 {
		t.Fatal("no rule matches: no scopes", p, err)
	}
	if is.hits.Load() != 1 {
		t.Fatal("keys fetched", is.hits.Load(), "times")
	}
	v.NameClaim = "email"
	if p, _ := authenticate(v, sign(t, "RS256", "r1", is.claims())); p.Name != "oidc:ops@example.com" {
		t.Fatal(p)
	}
}

// Tokens that are forged, for someone else, or out of date are refused.
func TestAuthenticateRefused(t *testing.T) {
	is := newIssuer(t)
	v := is.verifier()
	good := sign(t, "RS256", "r1", is.claims())
	parts := strings.Split(good, ".")
	with := func(k string, val any) string {
		c := is.claims()
		c[k] = val
		if val == nil {
			delete(c, k)
		}
		return sign(t, "RS256", "r1", c)
	}
	for name, tok := range map[string]string{
		"none":          sign(t, "none", "r1", is.claims()),
		"hmac":          sign(t, "HS256", "r1", is.claims()),
		"tampered":      parts[0] + "." + b64([]byte(`{"iss":"`+is.url+`","aud":"runbox","sub":"root"}`)) + "." + parts[2],
		"wrong key":     sign(t, "RS256", "e1", is.claims()),
		"wrong alg":     sign(t, "ES256", "r1", is.claims()),
		"unknown kid":   sign(t, "RS256", "zz", is.claims()),
		"issuer":        with("iss", "https://evil.example"),
		"audience":      with("aud", "other"),
		"expired":       with("exp", t0.Add(-2*time.Minute).Unix()),
		"no exp":        with("exp", nil),
		"not yet":       with("nbf", t0.Add(2*time.Minute).Unix()),
		"no sub":        with("sub", nil),
		"two parts":     "a.b",
		"bad header":    "!!.e30.x",
		"bad payload":   b64([]byte(`{"alg":"RS256"}`)) + ".!!.x",
		"bad signature": parts[0] + "." + parts[1] + ".!!",
	} {
		if _, err := authenticate(v, tok); !errors.Is(err, api.ErrUnauthenticated) {
			t.Error(name, err)
		}
	}
	req := httptest.NewRequest("GET", "/", nil)
	if _, err := v.Authenticate(req); !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatal("no header:", err)
	}
}

// Beside static tokens (api.Chain), an API token isn't mistaken for a JWT.
func TestChain(t *testing.T) {
	is := newIssuer(t)
	chain := api.Chain{api.Tokens{api.HashToken("static"): {Name: "ops"}}, is.verifier()}
	for tok, want := range map[string]string{"static": "ops", sign(t, "RS256", "r1", is.claims()): "oidc:alice"} {
		if p, err := authenticate2(chain, tok); err != nil || p.Name != want {
			t.Error(want, p, err)
		}
	}
	if is.hits.Load() != 1 {
		t.Fatal("a static token made a JWKS fetch")
	}
}

func authenticate2(a api.Auth, tok string) (api.Principal, error) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	return a.Authenticate(req)
}
