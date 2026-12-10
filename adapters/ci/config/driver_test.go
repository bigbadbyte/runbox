package config

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"gopkg.in/yaml.v3"
)

// plainDriver owns no keys: a profile of it has no driver hooks.
type plainDriver struct{}

func (plainDriver) Name() string                                       { return "zz-plain" }
func (plainDriver) Image() ci.ImageContract                            { return ci.ImageContract{} }
func (plainDriver) Open(context.Context, ci.PoolSpec) (ci.Pool, error) { return nil, nil }

func init() { ci.Register(plainDriver{}) }

func TestDriverKeysOwnedByDriver(t *testing.T) {
	for _, k := range []string{"app.clientID", "app.installationID", "app.privateKeyFile", "app.privateKey", "token"} {
		if !isDriverKey(k) || ReloadClass(k) != ReloadProfile {
			t.Errorf("%s: driver key %v, reload %q", k, isDriverKey(k), ReloadClass(k))
		}
	}
	if !isDriverKey("app") || isDriverKey("url") || ReloadClass("nope") != "" {
		t.Fatal("isDriverKey")
	}
	if sectionDescription("app") == "" || sectionDescription("runner") == "" {
		t.Fatal("section descriptions")
	}
}

func TestDriverValues(t *testing.T) {
	c := Default()
	if c.DriverValue("app.installationID") != "0" || c.DriverValue("nope") != "" {
		t.Fatal("zero values")
	}
	if err := c.SetDriverValue("url", "x"); err == nil {
		t.Fatal("url is not a driver key")
	}
	if err := c.SetDriverValue("app.installationID", "x"); err == nil {
		t.Fatal("not an integer accepted")
	}
	mustSetDriver(t, c, "app.installationID", "3")
	mustSetDriver(t, c, "app.privateKeyFile", "/k")
	if !slices.Equal(c.SecretFiles(), []string{"/k"}) {
		t.Fatalf("%v", c.SecretFiles())
	}
	mustSetDriver(t, c, "app.installationID", "0")
	if _, set := c.DriverValues["app.installationID"]; set {
		t.Fatal("0 clears an int key")
	}
	if c.resetDriverKeys("url") || !c.resetDriverKeys("app") || len(c.DriverValues) != 0 {
		t.Fatalf("reset: %v", c.DriverValues)
	}
}

func TestDriverYAMLErrors(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown top key": "bogus: 1\n",
		"scalar section":  "app: x\n",
		"list value":      "token: [a]\n",
		"bad int":         "app: {installationID: x}\n",
		"unknown below":   "app: {nope: 1}\n",
	} {
		if err := LoadBytes(Default(), []byte(doc), "c"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c := Default()
	if err := LoadBytes(c, []byte("token: t\napp: {clientID: x, privateKeyFile: ~}\n"), "c"); err != nil {
		t.Fatal(err)
	}
	if c.DriverValue("token") != "t" || c.DriverValue("app.clientID") != "x" || len(c.Rest) != 0 {
		t.Fatalf("%v", c.DriverValues)
	}
	if err := overlayNode(c, mapping(t, "app: {nope: 1}")); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("overlay: %v", err)
	}
}

func TestDriverWithoutKeys(t *testing.T) {
	c := Default()
	c.Driver, c.URL = "zz-plain", "https://ci.example/acme"
	if c.finalizeDriver(false) != nil || c.validateDriver() != nil || c.credentials() != (ci.Credentials{}) {
		t.Fatal("a driver without keys has no hooks")
	}
}

func mapping(t *testing.T, s string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Content[0]
}
