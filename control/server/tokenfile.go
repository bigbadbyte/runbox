package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/control/api"
)

// TokenFile is api.TokenStore in a tokens file (ReadTokens' format). It is
// read on each request, so a token issued or revoked (over the API or by
// editing the file) applies at once. Writes replace the file atomically
// (0600) and keep its other lines and comments.
type TokenFile struct {
	Path string

	mu sync.Mutex // serialises writes
}

func (f *TokenFile) read() (api.Tokens, []byte, error) {
	b, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, nil, err
	}
	toks, err := ReadTokens(bytes.NewReader(b))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", f.Path, err)
	}
	return toks, b, nil
}

func (f *TokenFile) Authenticate(r *http.Request) (api.Principal, error) {
	toks, _, err := f.read()
	if err != nil {
		return api.Principal{}, fmt.Errorf("%w: %v", api.ErrUnauthenticated, err)
	}
	return toks.Authenticate(r)
}

func (f *TokenFile) List(context.Context) ([]api.TokenInfo, error) {
	toks, _, err := f.read()
	if err != nil {
		return nil, err
	}
	out := []api.TokenInfo{}
	for _, p := range toks {
		out = append(out, api.TokenInfo{Name: p.Name, Scopes: p.Scopes})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *TokenFile) Issue(_ context.Context, name string, scopes []api.Scope) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	toks, b, err := f.read()
	if err != nil {
		return "", err
	}
	for _, p := range toks {
		if p.Name == name {
			return "", fmt.Errorf("%w: %q", api.ErrTokenExists, name)
		}
	}
	tok, line, err := NewToken(name, scopes)
	if err != nil {
		return "", fmt.Errorf("%w: %v", api.ErrBadToken, err)
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		b = append(b, '\n')
	}
	return tok, f.write(append(b, line+"\n"...))
}

func (f *TokenFile) Revoke(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, b, err := f.read()
	if err != nil {
		return err
	}
	var out []string
	for _, line := range strings.SplitAfter(string(b), "\n") {
		if fs := strings.Fields(line); len(fs) == 3 && fs[0] == name {
			continue
		}
		out = append(out, line)
	}
	return f.write([]byte(strings.Join(out, "")))
}

// write replaces the file with b through a 0600 temporary file.
func (f *TokenFile) write(b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(f.Path), ".tokens-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.Path)
}
