package hostsvc

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

// CacheClient talks to the registry cache's control socket:
//
//	PUT    /runners/<token>     register (idempotent)
//	DELETE /runners/<token>     unregister (drops creds and grants)
//	PUT    /runners             body ["tok", ...]: replace the whole set (re-sync)
//
// The socket is 0660, group gha-registry-cache.
type CacheClient struct{ s sock }

// NewCacheClient returns a client for the control socket at path.
func NewCacheClient(path string) *CacheClient {
	return &CacheClient{s: newSock(path, "registry-cache", "registry cache", 5*time.Second)}
}

// Register adds a runner token.
func (c *CacheClient) Register(ctx context.Context, token string) error {
	return c.s.do(ctx, http.MethodPut, "/runners/"+token, nil)
}

// Unregister removes a runner token.
func (c *CacheClient) Unregister(ctx context.Context, token string) error {
	return c.s.do(ctx, http.MethodDelete, "/runners/"+token, nil)
}

// Sync replaces the registry cache's runner set.
func (c *CacheClient) Sync(ctx context.Context, tokens []string) error {
	if tokens == nil {
		tokens = []string{}
	}
	return c.s.do(ctx, http.MethodPut, "/runners", tokens)
}

// NormRegistry is the registry cache's name for a registry: the host
// (and port) of s, lower case; Docker Hub's aliases are "docker.io".
func NormRegistry(s string) string {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.SplitN(s, "/", 2)[0]
	s = strings.ToLower(s)
	switch s {
	case "index.docker.io", "registry-1.docker.io", "docker.io":
		return "docker.io"
	}
	return s
}

// Runner env the gha-runner image reads to pull through the cache.
const (
	EnvCacheURL        = "GHA_REGISTRY_CACHE_URL"
	EnvCacheToken      = "GHA_REGISTRY_CACHE_TOKEN"
	EnvCacheRegistries = "GHA_REGISTRY_CACHE_REGISTRIES"
)

// CacheEnv is the registry cache client env of one runner, or nil unless
// url, token and registries are all set.
func CacheEnv(url, token string, registries []string) map[string]string {
	if url == "" || token == "" || len(registries) == 0 {
		return nil
	}
	regs := strings.Join(registries, ",")
	return map[string]string{
		EnvCacheURL: url, EnvCacheToken: token, EnvCacheRegistries: regs,
		// runner images built before 0.6.0 read the old names
		"GHA_GATEWAY_URL": url, "GHA_GATEWAY_TOKEN": token, "GHA_GATEWAY_REGISTRIES": regs,
	}
}

// NewToken is a fresh runner token (32 random bytes, URL-safe base64).
func NewToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (Go 1.24+)
	return base64.RawURLEncoding.EncodeToString(b)
}
