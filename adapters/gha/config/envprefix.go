package config

import (
	"fmt"
	"regexp"
	"strings"
)

// DefaultEnvPrefix is gha-scaleset's env prefix (GHA_SCALESET_<KEY>).
const DefaultEnvPrefix = "GHA_SCALESET_"

// envPrefix is this process's prefix (RFC 002: a CI profile's own).
var envPrefix = DefaultEnvPrefix

var envPrefixRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*_$`)

// SetEnvPrefix sets the env prefix for env names, env parsing and help
// texts. Set once at startup, before anything reads the config.
func SetEnvPrefix(p string) error {
	if !envPrefixRE.MatchString(p) {
		return fmt.Errorf("env prefix %q: want upper-case letters, digits and _, ending in _", p)
	}
	envPrefix = p
	return nil
}

// namePrefix starts the runner name default <namePrefix><profile>- (RFC
// 002: a CI profile's own).
var namePrefix = "gha-"

// SetNamePrefix sets the runner name default's prefix. Set once at startup.
func SetNamePrefix(p string) { namePrefix = p }

// EnvPrefix is the current env prefix.
func EnvPrefix() string { return envPrefix }

// envText renders a help text written with gha-scaleset's prefix for the
// current one (identical for the default).
func envText(s string) string {
	if envPrefix == DefaultEnvPrefix {
		return s
	}
	return strings.ReplaceAll(s, DefaultEnvPrefix, envPrefix)
}
