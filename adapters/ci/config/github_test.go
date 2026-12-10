package config

import (
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/testutil"
)

// The config tests use gha-scaleset's documents: the GitHub driver's keys
// (app.*, token), from a stand-in with the same keys and checks (the real
// driver: adapters/gha/configtest), and its runtimes.
func init() {
	testutil.RegisterAppDriver("github")
	testutil.RegisterGHARuntimes()
}

func mustSetDriver(t *testing.T, c *Config, key, v string) {
	t.Helper()
	if err := c.SetDriverValue(key, v); err != nil {
		t.Fatal(err)
	}
}

// hasApp: any app.* key set.
func hasApp(c *Config) bool {
	for k := range c.DriverValues {
		if strings.HasPrefix(k, "app.") {
			return true
		}
	}
	return false
}
