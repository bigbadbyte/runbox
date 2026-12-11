package oidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// Claims are a token's payload.
type Claims map[string]any

type header struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

// token is a parsed, not yet verified JWT (compact JWS).
type token struct {
	header header
	claims Claims
	signed []byte // header.payload, what the signature covers
	sig    []byte
}

var errMalformed = errors.New("oidc: malformed token")

func parse(tok string) (token, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return token{}, errMalformed
	}
	var t token
	if err := decodePart(parts[0], &t.header); err != nil {
		return token{}, err
	}
	if err := decodePart(parts[1], &t.claims); err != nil {
		return token{}, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return token{}, errMalformed
	}
	t.signed, t.sig = []byte(parts[0]+"."+parts[1]), sig
	return t, nil
}

func decodePart(s string, out any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, out) != nil {
		return errMalformed
	}
	return nil
}

// verifier checks a signature over signed with key.
type verifier func(key crypto.PublicKey, signed, sig []byte) error

// algs are the accepted signature algorithms (add one: add an entry).
// "none" and the HMAC ones are left out on purpose: an issuer signs with
// a private key, so only its published public keys verify.
var algs = map[string]verifier{"RS256": rs256, "ES256": es256}

var errSignature = errors.New("oidc: bad signature")

func rs256(key crypto.PublicKey, signed, sig []byte) error {
	k, ok := key.(*rsa.PublicKey)
	if !ok {
		return fmt.Errorf("%w: RS256 needs an RSA key", errSignature)
	}
	h := sha256.Sum256(signed)
	if rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], sig) != nil {
		return errSignature
	}
	return nil
}

func es256(key crypto.PublicKey, signed, sig []byte) error {
	k, ok := key.(*ecdsa.PublicKey)
	if !ok || len(sig) != 64 {
		return fmt.Errorf("%w: ES256 needs a P-256 key and a 64-byte signature", errSignature)
	}
	h := sha256.Sum256(signed)
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(k, h[:], r, s) {
		return errSignature
	}
	return nil
}
