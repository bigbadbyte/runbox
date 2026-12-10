// Package configtest checks the generic config package (adapters/ci/config)
// against what the GitHub binary ships: the real GitHub driver's keys, the
// committed schema, the examples, the deploy example, PARITY.md and the
// golden flags/env/-print-config files (RFC 002: unchanged).
package configtest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/testutil"
	_ "github.com/bigbadbyte/runbox/adapters/gha/driver/github"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// gha-scaleset's runtimes (the adapter's app registers only what it has
// ported; these tests pin gha-scaleset's documents).
func init() { testutil.RegisterGHARuntimes() }

func writeKey(t *testing.T) string {
	t.Helper()
	k := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(k, []byte("-----BEGIN RSA PRIVATE KEY-----\nx\n-----END RSA PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return k
}

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustSetDriver(t *testing.T, c *config.Config, key, v string) {
	t.Helper()
	if err := c.SetDriverValue(key, v); err != nil {
		t.Fatal(err)
	}
}

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(config.Schema()))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(config.SchemaID, doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(config.SchemaID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func yamlToJSONValue(t *testing.T, path string) any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	j, _ := json.Marshal(v)
	out, err := jsonschema.UnmarshalJSON(bytes.NewReader(j))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func profile(t *testing.T, r *config.Resolved, name string) *config.Config {
	t.Helper()
	for _, p := range r.Profiles {
		if p.ID == name {
			return p.Config
		}
	}
	t.Fatalf("profile %q not active (have %v)", name, r.Names())
	return nil
}

// hasApp: any app.* key set.
func hasApp(c *config.Config) bool {
	for k := range c.DriverValues {
		if strings.HasPrefix(k, "app.") {
			return true
		}
	}
	return false
}
