// Package kv is the control plane's name→value stores (RFC 005 design 6, 7):
// variables (plain, readable) and secrets (sealed at rest, never read back
// through the API). Defaults: Memory, and File (a JSON file; with a Key, an
// AES-256-GCM sealed one). Add a backend (Vault, SOPS, …): implement Store.
package kv

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
)

// Store keeps named values.
type Store interface {
	Set(ctx context.Context, name, value string) error
	// Delete removes name; an unknown name is no error.
	Delete(ctx context.Context, name string) error
	// Names lists the stored names, sorted.
	Names(ctx context.Context) ([]string, error)
	// Get returns the values of names (all names: nil); unknown ones are left out.
	Get(ctx context.Context, names []string) (map[string]string, error)
}

// ErrName: a name isn't a valid identifier.
var ErrName = errors.New("kv: a name is a letter or _, then letters, digits or _")

var namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CheckName refuses names a workflow couldn't use (vars.NAME, secrets.NAME).
func CheckName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrName, name)
	}
	return nil
}

// Memory is a Store in memory (tests, a server whose values may be lost).
type Memory struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *Memory) Set(_ context.Context, name, value string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[name] = value
	return nil
}

func (s *Memory) Delete(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, name)
	return nil
}

func (s *Memory) Names(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sortedKeys(s.m), nil
}

func (s *Memory) Get(_ context.Context, names []string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return pick(s.m, names), nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// pick copies the entries of names (nil: all) out of m.
func pick(m map[string]string, names []string) map[string]string {
	out := map[string]string{}
	if names == nil {
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	for _, n := range names {
		if v, ok := m[n]; ok {
			out[n] = v
		}
	}
	return out
}
