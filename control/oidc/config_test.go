package oidc

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
)

func known(s api.Scope) bool { return s == api.ScopeRead }

func TestReadConfig(t *testing.T) {
	good := `{"issuer": "https://id.example", "audience": "runbox", "rules": [{"claim": "groups", "value": "ci", "scopes": ["runs:read"]}]}`
	if c, err := ReadConfig([]byte(good), known); err != nil || c.Rules[0].Value != "ci" {
		t.Fatal(c, err)
	}
	for _, ok := range []string{"http://127.0.0.1:5556", "http://localhost:1"} {
		if _, err := ReadConfig([]byte(strings.Replace(good, "https://id.example", ok, 1)), known); err != nil {
			t.Error(ok, err)
		}
	}
	for name, bad := range map[string]string{
		"json":      `{`,
		"unknown":   `{"isuer": "x"}`,
		"http":      strings.Replace(good, "https://id.example", "http://id.example", 1),
		"no url":    strings.Replace(good, "https://id.example", "id", 1),
		"jwks http": strings.Replace(good, `"audience"`, `"jwks_url": "http://id.example/k", "audience"`, 1),
		"audience":  strings.Replace(good, `"runbox"`, `""`, 1),
		"no rules":  `{"issuer": "https://id.example", "audience": "runbox", "rules": []}`,
		"no claim":  strings.Replace(good, `"groups"`, `""`, 1),
		"scope":     strings.Replace(good, `"runs:read"`, `"runs:write"`, 1),
	} {
		if _, err := ReadConfig([]byte(bad), known); err == nil {
			t.Error(name)
		}
	}
	jwks := strings.Replace(good, `"audience"`, `"jwks_url": "https://id.example/k", "audience"`, 1)
	if c, err := ReadConfig([]byte(jwks), known); err != nil || c.JWKSURL == "" {
		t.Fatal(c, err)
	}
}

// keysServer serves a JWKS document body (or status) at /keys.
func keysServer(t *testing.T, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Fetch failures surface; a missing kid isn't fetched again within
// refetchEvery, but is after it.
func TestRemote(t *testing.T) {
	is := newIssuer(t)
	now := t0
	r := &Remote{Issuer: is.url, Now: func() time.Time { return now }}
	if _, err := r.Key(bg, "zz"); !errors.Is(err, ErrNoKey) {
		t.Fatal(err)
	}
	if _, err := r.Key(bg, "zz"); !errors.Is(err, ErrNoKey) || is.hits.Load() != 1 {
		t.Fatal(err, is.hits.Load())
	}
	now = now.Add(refetchEvery)
	if k, err := r.Key(bg, "r1"); err != nil || k == nil {
		t.Fatal(k, err)
	}
	if _, err := r.Key(bg, "zz"); !errors.Is(err, ErrNoKey) || is.hits.Load() != 2 {
		t.Fatal(err, is.hits.Load())
	}
	for name, url := range map[string]string{
		"status":   keysServer(t, 500, ""),
		"json":     keysServer(t, 200, "{"),
		"refused":  "http://127.0.0.1:1",
		"bad url":  "http://[::1",
		"jwks uri": keysServer(t, 200, `{"jwks_uri": "http://evil.example/keys"}`),
	} {
		if _, err := (&Remote{Issuer: url}).Key(bg, "r1"); err == nil || errors.Is(err, ErrNoKey) {
			t.Error(name, err)
		}
	}
	if _, err := (&Remote{URL: keysServer(t, 200, `{"keys": []}`)}).Key(bg, "r1"); !errors.Is(err, ErrNoKey) {
		t.Fatal(err)
	}
}

// Keys that can't be used are skipped, not fatal.
func TestKeySet(t *testing.T) {
	var keys []jwk
	_ = json.Unmarshal([]byte(`[
		{"kty": "oct", "kid": "a", "k": "c2VjcmV0"},
		{"kty": "RSA", "kid": "b", "use": "enc", "n": "AQAB", "e": "AQAB"},
		{"kty": "RSA", "kid": "c", "n": "AQAB", "e": "AQAB"},
		{"kty": "RSA", "kid": "d", "n": "!!", "e": "AQAB"},
		{"kty": "EC", "kid": "e", "crv": "P-384", "x": "AA", "y": "AA"},
		{"kty": "EC", "kid": "f", "crv": "P-256", "x": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "y": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
	]`), &keys)
	if got := keySet(keys); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestVerifyBadSignatures(t *testing.T) {
	if es256(&ecPriv.PublicKey, []byte("x"), make([]byte, 64)) == nil {
		t.Fatal("zero ES256 signature")
	}
	if rs256(&rsaPriv.PublicKey, []byte("x"), []byte("sig")) == nil {
		t.Fatal("bad RS256 signature")
	}
	if has(42, "x") || !has([]any{"a", 1, "x"}, "x") {
		t.Fatal("has")
	}
}
