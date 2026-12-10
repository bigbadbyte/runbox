package config

import (
	"strings"
	"testing"

	// The config tests use the GitHub driver's keys (app.*, token), as gha-scaleset's did.
	_ "github.com/bigbadbyte/runbox/adapters/gha/driver/github"
)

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
