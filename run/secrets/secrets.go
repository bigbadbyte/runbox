// Package secrets is the SecretSource port of a run (RFC 004 design 4):
// where secret values come from. Local defaults: File (NAME=value lines) and
// Env (named variables of the caller's environment). RFC 005 adds a store.
// Add a source: implement Source.
package secrets

import (
	"context"
	"fmt"
	"strings"
)

// Source adds its secrets to into; later sources override earlier ones.
type Source interface {
	Load(ctx context.Context, into map[string]string) error
}

// Load runs the sources in order into one map.
func Load(ctx context.Context, srcs ...Source) (map[string]string, error) {
	out := map[string]string{}
	for _, s := range srcs {
		if err := s.Load(ctx, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// File reads NAME=value lines (blank lines and # comments skipped; the value
// is everything after the first '=', kept as is).
type File struct {
	Path string
	Read func(string) ([]byte, error)
}

func (f File) Load(_ context.Context, into map[string]string) error {
	b, err := f.Read(f.Path)
	if err != nil {
		return fmt.Errorf("secret file: %w", err)
	}
	for i, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" {
			return fmt.Errorf("secret file %s:%d: want NAME=value", f.Path, i+1)
		}
		into[k] = v
	}
	return nil
}

// Env takes the named variables from an environment; a missing one is an
// error (an empty secret would pass silently).
type Env struct {
	Names []string
	Env   map[string]string
}

func (e Env) Load(_ context.Context, into map[string]string) error {
	for _, n := range e.Names {
		v, ok := e.Env[n]
		if !ok {
			return fmt.Errorf("secret %s: not in the environment", n)
		}
		into[n] = v
	}
	return nil
}
