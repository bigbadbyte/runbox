package config

import (
	"fmt"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// Deprecated names (0.6.0: the registry gateway became the registry cache).
// Accepted for one release with a warning, then removed:
//
//	YAML    gateway:            -> registryCache:
//	flags   --gateway.<key>     -> --registryCache.<key>
//	env     GHA_SCALESET_GATEWAY_<KEY> -> GHA_SCALESET_REGISTRYCACHE_<KEY>
const oldCacheKey, newCacheKey = "gateway", "registryCache"

var (
	deprecMu    sync.Mutex
	deprecNotes []string
)

func deprecated(format string, a ...any) {
	deprecMu.Lock()
	defer deprecMu.Unlock()
	n := fmt.Sprintf(format, a...)
	for _, x := range deprecNotes {
		if x == n {
			return
		}
	}
	deprecNotes = append(deprecNotes, n)
}

// Deprecations returns (and clears) the deprecation notes collected while
// loading, for the caller to log as warnings.
func Deprecations() []string {
	deprecMu.Lock()
	defer deprecMu.Unlock()
	out := deprecNotes
	deprecNotes = nil
	return out
}

// renameDeprecatedYAML rewrites a top-level `gateway:` mapping key to
// `registryCache:` (in the root and in every aux profile). Both set = error.
func renameDeprecatedYAML(b []byte, path string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil || len(doc.Content) == 0 {
		return b, nil // the real decoder reports the error
	}
	changed, err := renameKey(doc.Content[0], path, "")
	if err != nil {
		return nil, err
	}
	if !changed {
		return b, nil
	}
	return yaml.Marshal(&doc)
}

func renameKey(m *yaml.Node, path, where string) (bool, error) {
	if m.Kind != yaml.MappingNode {
		return false, nil
	}
	changed := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Value == oldCacheKey {
			if hasKey(m, newCacheKey) {
				return false, fmt.Errorf("%s: both %s%s: and %s%s: set; keep only %s:", path, where, oldCacheKey, where, newCacheKey, newCacheKey)
			}
			k.Value = newCacheKey
			deprecated("%s: %s%s: is deprecated, rename it to %s%s: (accepted until 0.7.0)", path, where, oldCacheKey, where, newCacheKey)
			changed = true
		}
	}
	if where != "" { // aux profiles have no aux of their own
		return changed, nil
	}
	err := eachAuxProfile(m, func(pm *yaml.Node, w string) error {
		c, err := renameKey(pm, path, w)
		changed = changed || c
		return err
	})
	return changed, err
}

// renameDeprecatedArgs maps --gateway.<key> (and --aux.<p>.gateway.<key>)
// flags to the new name.
func renameDeprecatedArgs(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = a
		if a == "--" {
			copy(out[i:], args[i:])
			break
		}
		dash := a[:len(a)-len(strings.TrimLeft(a, "-"))]
		name := strings.TrimLeft(a, "-")
		if dash == "" {
			continue
		}
		for _, pre := range []string{"", "aux."} {
			if pre == "aux." {
				p, rest, ok := strings.Cut(strings.TrimPrefix(name, "aux."), ".")
				if !strings.HasPrefix(name, "aux.") || !ok || !strings.HasPrefix(rest, oldCacheKey+".") {
					continue
				}
				out[i] = dash + "aux." + p + "." + newCacheKey + strings.TrimPrefix(rest, oldCacheKey)
				deprecated("flag %s%s is deprecated, use %s", dash, strings.SplitN(name, "=", 2)[0], strings.SplitN(out[i], "=", 2)[0])
			} else if strings.HasPrefix(name, oldCacheKey+".") {
				out[i] = dash + newCacheKey + strings.TrimPrefix(name, oldCacheKey)
				deprecated("flag %s%s is deprecated, use %s", dash, strings.SplitN(name, "=", 2)[0], strings.SplitN(out[i], "=", 2)[0])
			}
		}
	}
	return out
}

// RenameDeprecatedArgs is renameDeprecatedArgs for cmd/gha-scaleset (before
// the flag set parses).
func RenameDeprecatedArgs(args []string) []string { return renameDeprecatedArgs(args) }

// deprecatedEnv maps GHA_SCALESET_GATEWAY_<KEY> to the new name for lookups
// of GHA_SCALESET_REGISTRYCACHE_<KEY> (the new name wins if both are set).
func deprecatedEnv(getenv func(string) (string, bool)) func(string) (string, bool) {
	const oldP, newP = "GHA_SCALESET_GATEWAY_", "GHA_SCALESET_REGISTRYCACHE_"
	return func(name string) (string, bool) {
		if v, ok := getenv(name); ok {
			return v, ok
		}
		if strings.HasPrefix(name, newP) {
			old := oldP + strings.TrimPrefix(name, newP)
			if v, ok := getenv(old); ok {
				deprecated("env %s is deprecated, use %s", old, name)
				return v, ok
			}
		}
		return "", false
	}
}

// renameDeprecatedAuxEnv maps GHA_SCALESET_AUX_<P>_GATEWAY_<KEY>.
func renameDeprecatedAuxEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "GHA_SCALESET_AUX_") && strings.Contains(k, "_GATEWAY_") {
			nk := strings.Replace(k, "_GATEWAY_", "_REGISTRYCACHE_", 1)
			deprecated("env %s is deprecated, use %s", k, nk)
			kv = nk + "=" + v
		}
		out = append(out, kv)
	}
	return out
}

// eachAuxProfile calls f for every profile mapping under aux: in m (a root
// mapping), with the key prefix "aux.<name>.".
func eachAuxProfile(m *yaml.Node, f func(profile *yaml.Node, where string) error) error {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if v := m.Content[i+1]; m.Content[i].Value == "aux" && v.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(v.Content); j += 2 {
				if err := f(v.Content[j+1], "aux."+v.Content[j].Value+"."); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func hasKey(m *yaml.Node, key string) bool {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return true
		}
	}
	return false
}
