package server

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"github.com/bigbadbyte/runbox/control/api"
)

// Scopes are the scopes a token may carry (add one: add an entry).
var Scopes = map[api.Scope]bool{api.ScopeRead: true, api.ScopeWrite: true, api.ScopeWork: true, api.ScopePool: true,
	api.ScopeVarsRead: true, api.ScopeVarsWrite: true, api.ScopeSecrets: true, api.ScopeAdmin: true}

// ReadTokens reads a tokens file: one "<name> <sha256 hex of the token>
// <scope>[,<scope>…]" line per token; blank lines and # comments are
// skipped. The file holds hashes only, so reading it reveals no token.
func ReadTokens(r io.Reader) (api.Tokens, error) {
	out := api.Tokens{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		hash, p, err := tokenLine(line)
		if err != nil {
			return nil, fmt.Errorf("tokens line %d: %w", n, err)
		}
		if _, dup := out[hash]; dup {
			return nil, fmt.Errorf("tokens line %d: the same token twice", n)
		}
		out[hash] = p
	}
	return out, sc.Err()
}

func tokenLine(line string) (string, api.Principal, error) {
	f := strings.Fields(line)
	if len(f) != 3 {
		return "", api.Principal{}, fmt.Errorf("want <name> <sha256> <scopes>")
	}
	if b, err := hex.DecodeString(f[1]); err != nil || len(b) != 32 {
		return "", api.Principal{}, fmt.Errorf("%q is not a sha256 hex digest", f[1])
	}
	p := api.Principal{Name: f[0]}
	for _, s := range strings.Split(f[2], ",") {
		if !Scopes[api.Scope(s)] {
			return "", api.Principal{}, fmt.Errorf("unknown scope %q", s)
		}
		p.Scopes = append(p.Scopes, api.Scope(s))
	}
	return strings.ToLower(f[1]), p, nil
}

// NewToken returns a random token and its tokens-file line.
func NewToken(name string, scopes []api.Scope) (token, line string, err error) {
	if strings.ContainsAny(name, " \t\n") || name == "" {
		return "", "", fmt.Errorf("token name %q: want one word", name)
	}
	var ss []string
	for _, s := range scopes {
		if !Scopes[s] {
			return "", "", fmt.Errorf("unknown scope %q", s)
		}
		ss = append(ss, string(s))
	}
	if ss == nil {
		return "", "", fmt.Errorf("a token needs a scope")
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	token = "rbx_" + hex.EncodeToString(b)
	return token, name + " " + api.HashToken(token) + " " + strings.Join(ss, ","), nil
}
