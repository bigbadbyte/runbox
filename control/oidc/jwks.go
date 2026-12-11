package oidc

import (
	"context"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Keys finds an issuer's public key by its key ID (the token's kid).
type Keys interface {
	Key(ctx context.Context, kid string) (crypto.PublicKey, error)
}

// ErrNoKey: the issuer publishes no key with the token's kid.
var ErrNoKey = errors.New("oidc: no such key")

// refetchEvery limits how often Remote asks the issuer again (for a new
// kid after a key rotation, or after a failed fetch).
const refetchEvery = 30 * time.Second

// Remote is Keys from the issuer's JWKS: URL, or the jwks_uri of the
// issuer's discovery document. It keeps the keys and fetches them again
// when a token names an unknown kid, at most every refetchEvery.
type Remote struct {
	Issuer, URL string
	HTTP        *http.Client     // nil: a client with a 10 s timeout
	Now         func() time.Time // nil: time.Now

	mu      sync.Mutex
	keys    map[string]crypto.PublicKey
	fetched time.Time
}

func (r *Remote) Key(ctx context.Context, kid string) (crypto.PublicKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if k, ok := r.keys[kid]; ok {
		return k, nil
	}
	now := r.now()
	if !r.fetched.IsZero() && now.Sub(r.fetched) < refetchEvery {
		return nil, fmt.Errorf("%w %q", ErrNoKey, kid)
	}
	r.fetched = now
	keys, err := r.fetch(ctx)
	if err != nil {
		return nil, err
	}
	r.keys = keys
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("%w %q", ErrNoKey, kid)
}

func (r *Remote) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Remote) fetch(ctx context.Context) (map[string]crypto.PublicKey, error) {
	jwksURL := r.URL
	if jwksURL == "" {
		var doc struct {
			JWKSURI string `json:"jwks_uri"`
		}
		if err := r.get(ctx, strings.TrimRight(r.Issuer, "/")+"/.well-known/openid-configuration", &doc); err != nil {
			return nil, err
		}
		if err := secureURL(doc.JWKSURI); err != nil {
			return nil, fmt.Errorf("oidc: discovery jwks_uri: %w", err)
		}
		jwksURL = doc.JWKSURI
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := r.get(ctx, jwksURL, &set); err != nil {
		return nil, err
	}
	return keySet(set.Keys), nil
}

// get fetches a JSON document (at most 1 MiB).
func (r *Remote) get(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	hc := r.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("oidc: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oidc: GET %s: %s", url, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("oidc: GET %s: %w", url, err)
	}
	return nil
}

// jwk is one JSON Web Key (RFC 7517) of the kinds runbox reads.
type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// ktys read a key by its type (add one: add an entry).
var ktys = map[string]func(jwk) (crypto.PublicKey, error){"RSA": rsaKey, "EC": ecKey}

// keySet keeps the signing keys it can read; others are skipped.
func keySet(keys []jwk) map[string]crypto.PublicKey {
	out := map[string]crypto.PublicKey{}
	for _, k := range keys {
		read, ok := ktys[k.Kty]
		if !ok || (k.Use != "" && k.Use != "sig") {
			continue
		}
		if pub, err := read(k); err == nil {
			out[k.Kid] = pub
		}
	}
	return out
}

var errKey = errors.New("oidc: unusable key")

func rsaKey(k jwk) (crypto.PublicKey, error) {
	n, err1 := base64.RawURLEncoding.DecodeString(k.N)
	e, err2 := base64.RawURLEncoding.DecodeString(k.E)
	if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
		return nil, errKey
	}
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	if pub.N.BitLen() < 2048 || pub.E < 3 {
		return nil, fmt.Errorf("%w: RSA keys need 2048 bits", errKey)
	}
	return pub, nil
}

func ecKey(k jwk) (crypto.PublicKey, error) {
	x, err1 := base64.RawURLEncoding.DecodeString(k.X)
	y, err2 := base64.RawURLEncoding.DecodeString(k.Y)
	if k.Crv != "P-256" || err1 != nil || err2 != nil || len(x) != 32 || len(y) != 32 {
		return nil, errKey
	}
	point := append(append([]byte{4}, x...), y...)
	if _, err := ecdh.P256().NewPublicKey(point); err != nil { // checks the point is on the curve
		return nil, errKey
	}
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, nil
}
