package actions

import (
	"os"
	"path/filepath"
)

// Environment variables FromEnv reads.
const (
	EnvToken = "RUNBOX_ACTIONS_TOKEN" // a forge token (masked; never given to steps)
	EnvURL   = "RUNBOX_ACTIONS_URL"   // the forge ("": https://github.com)
	EnvCache = "RUNBOX_ACTIONS_CACHE" // the cache directory
)

// FromEnv is the default source (Q40): Git configured from env. The cache
// is RUNBOX_ACTIONS_CACHE, else $XDG_CACHE_HOME/runbox/actions, else
// $HOME/.cache/runbox/actions, else under the temp directory. It also
// returns env without the token, for the steps.
func FromEnv(env map[string]string) (Source, map[string]string) {
	rest := make(map[string]string, len(env))
	for k, v := range env {
		if k != EnvToken {
			rest[k] = v
		}
	}
	return Git{Base: env[EnvURL], Cache: cacheDir(env), Token: env[EnvToken]}, rest
}

func cacheDir(env map[string]string) string {
	switch {
	case env[EnvCache] != "":
		return env[EnvCache]
	case env["XDG_CACHE_HOME"] != "":
		return filepath.Join(env["XDG_CACHE_HOME"], "runbox", "actions")
	case env["HOME"] != "":
		return filepath.Join(env["HOME"], ".cache", "runbox", "actions")
	}
	return filepath.Join(os.TempDir(), "runbox-actions")
}
