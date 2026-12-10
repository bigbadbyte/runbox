package scaler

import (
	"context"
	"maps"
	"sort"
)

// RegistryCache is the registry cache control client the scaler needs
// (gha-scaleset rfc GHA-006). nil = runners pull directly.
type RegistryCache interface {
	Register(ctx context.Context, token string) error
	Unregister(ctx context.Context, token string) error
}

// LabelCacheToken is the sandbox label holding a runner's registry cache
// token, so a restarted adapter re-registers the runners it adopts. The
// hub profile's Prepare copies it from the runner env (TokenEnv).
const LabelCacheToken = "registry-cache-token"

// Cache configures per-runner registry cache access: each runner gets its
// own token, registered before its sandbox starts and unregistered when it
// is gone. Env turns a token into the runner's env.
type Cache struct {
	Client   RegistryCache
	Env      func(token string) map[string]string
	NewToken func() string
}

func (c Cache) enabled() bool { return c.Client != nil && c.Env != nil && c.NewToken != nil }

// cacheEnvLocked registers a new token and returns env plus the cache env
// (env unchanged without a cache). A failed register only means this
// runner pulls directly until the next sync.
func (s *Scaler) cacheEnvLocked(ctx context.Context, name string, env map[string]string) (map[string]string, string) {
	if !s.o.Cache.enabled() {
		return env, ""
	}
	tok := s.o.Cache.NewToken()
	if err := s.o.Cache.Client.Register(ctx, tok); err != nil {
		s.log.Warn("registry cache unreachable; runner pulls directly", "runner", name, "err", err)
	}
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, s.o.Cache.Env(tok))
	return out, tok
}

// uncache unregisters a token ("" = none).
func (s *Scaler) uncache(ctx context.Context, name, tok string) {
	if tok == "" || !s.o.Cache.enabled() {
		return
	}
	if err := s.o.Cache.Client.Unregister(context.WithoutCancel(ctx), tok); err != nil {
		s.log.Warn("registry cache unregister failed; dropped at the next sync", "runner", name, "err", err)
	}
}

// adoptCache re-registers an adopted runner's token (labels from the hub).
func (s *Scaler) adoptCache(ctx context.Context, name string, labels map[string]string) string {
	tok := labels[LabelCacheToken]
	if tok == "" || !s.o.Cache.enabled() {
		return ""
	}
	if err := s.o.Cache.Client.Register(ctx, tok); err != nil {
		s.log.Warn("re-register adopted runner with the registry cache failed; it pulls directly until the next sync", "runner", name, "err", err)
	}
	return tok
}

// CacheTokens returns the registry cache tokens of all tracked runners,
// sorted (for the periodic re-sync after a registry cache restart).
func (s *Scaler) CacheTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for _, r := range s.runners {
		if r.cacheToken != "" {
			out = append(out, r.cacheToken)
		}
	}
	sort.Strings(out)
	return out
}

// changed tells OnChange (if set) that the runner set changed.
func (s *Scaler) changed() {
	if s.o.OnChange != nil {
		s.o.OnChange()
	}
}
