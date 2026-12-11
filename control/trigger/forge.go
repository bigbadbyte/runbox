package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"sync"
)

// Forge reads one forge's webhooks (add a forge: a type plus RegisterForge).
type Forge interface {
	// Verify checks a delivery's signature against a hook's secret.
	Verify(h http.Header, body []byte, secret string) error
	// Parse reads a verified delivery: the events it fires (none: e.g. a
	// ping).
	Parse(h http.Header, body []byte) ([]Event, error)
}

var (
	forgesMu sync.RWMutex
	forges   = map[string]Forge{}
)

// RegisterForge adds a forge under the name /api/v1/hooks/{forge} uses.
func RegisterForge(name string, f Forge) {
	forgesMu.Lock()
	defer forgesMu.Unlock()
	forges[name] = f
}

func forgeNamed(name string) (Forge, bool) {
	forgesMu.RLock()
	defer forgesMu.RUnlock()
	f, ok := forges[name]
	return f, ok
}

// ErrSignature: no hook's secret verifies a delivery.
var ErrSignature = errors.New("trigger: bad or missing webhook signature")

// Hook is a configured webhook: deliveries signed with its secret fire the
// registered workflows it names (none: all of them).
type Hook struct {
	Forge     string   `json:"forge"`
	Secret    string   `json:"secret"`
	Workflows []string `json:"workflows,omitempty"`
}

// Hooks is where hooks are configured.
type Hooks interface {
	// Hooks returns the hooks by name.
	Hooks(ctx context.Context) (map[string]Hook, error)
}

// HookFile is Hooks in a JSON file ({"name": {"forge": …, "secret": …}}),
// read on each delivery so edits apply without a restart. Keep it 0600.
type HookFile struct{ Path string }

func (f HookFile) Hooks(context.Context) (map[string]Hook, error) {
	raw, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, err
	}
	var out map[string]Hook
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("hooks file %s: %w", f.Path, err)
	}
	return out, nil
}

// StaticHooks is Hooks in memory.
type StaticHooks map[string]Hook

func (s StaticHooks) Hooks(context.Context) (map[string]Hook, error) { return s, nil }

// verified is the name and hook (of forge) whose secret signs the delivery.
func verified(hooks map[string]Hook, forge string, f Forge, h http.Header, body []byte) (string, Hook, error) {
	names := make([]string, 0, len(hooks))
	for n := range hooks {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		hk := hooks[n]
		if hk.Forge == forge && hk.Secret != "" && f.Verify(h, body, hk.Secret) == nil {
			return n, hk, nil
		}
	}
	return "", Hook{}, ErrSignature
}
