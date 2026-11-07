package config

import (
	"os"
	"strings"
	"testing"
)

// 0.6.0: gateway -> registryCache. Old names keep working for one release.
func TestDeprecatedGatewayAlias(t *testing.T) {
	Deprecations()
	r, err := resolveFile(t, gwBase+"gateway: {enabled: true, listen: 10.213.0.1:5501}\nrunner: {registries: [ghcr.io]}\n", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r.RegistryCache.Enabled || r.RegistryCache.Listen != "10.213.0.1:5501" {
		t.Fatalf("alias not applied: %+v", r.RegistryCache)
	}
	if d := strings.Join(Deprecations(), "\n"); !strings.Contains(d, "gateway: is deprecated, rename it to registryCache:") {
		t.Fatalf("no deprecation note: %q", d)
	}
	if _, err := resolveFile(t, gwBase+"gateway: {enabled: true}\nregistryCache: {enabled: true}\n", nil, nil); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("both keys accepted: %v", err)
	}
	if _, err := resolveFile(t, gwBase+"registryCache: {enabled: true}\nrunner: {registries: [ghcr.io]}\n", nil, nil); err != nil {
		t.Fatal(err)
	}
	if d := Deprecations(); len(d) != 0 {
		t.Fatalf("new name produced notes: %v", d)
	}
}

func TestDeprecatedFlagsAndEnv(t *testing.T) {
	Deprecations()
	got := renameDeprecatedArgs([]string{"--gateway.dir", "/x", "-gateway.listen=1.2.3.4:1", "--aux.acme.gateway.dir=/y", "--registryCache.enabled=true", "--", "--gateway.dir"})
	want := []string{"--registryCache.dir", "/x", "-registryCache.listen=1.2.3.4:1", "--aux.acme.registryCache.dir=/y", "--registryCache.enabled=true", "--", "--gateway.dir"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("args:\n got %v\nwant %v", got, want)
	}
	env := map[string]string{"GHA_SCALESET_GATEWAY_DIR": "/old", "GHA_SCALESET_GATEWAY_LISTEN": "1.1.1.1:1", "GHA_SCALESET_REGISTRYCACHE_LISTEN": "2.2.2.2:2"}
	c := Default()
	if err := ApplyEnv(c, func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
		t.Fatal(err)
	}
	if c.RegistryCache.Dir != "/old" || c.RegistryCache.Listen != "2.2.2.2:2" {
		t.Fatalf("env alias: dir=%q listen=%q (new name must win)", c.RegistryCache.Dir, c.RegistryCache.Listen)
	}
	if n := len(Deprecations()); n == 0 {
		t.Fatal("no deprecation notes for old env/flags")
	}
}

// Docs must not describe removed/renamed things as current (0.6.0 rename).
func TestNoStaleNamesInSchemaAndExamples(t *testing.T) {
	stale := []string{"gha-scaleset gateway", "gha-gateway", "GHA_GATEWAY_", "/srv/gha/cache", "gateway.enabled",
		"gateway-storage.sh", "created + firewalled by deploy/setup-network.sh", "no gateway for"}
	check := func(name, s string) {
		for _, x := range stale {
			if strings.Contains(s, x) {
				t.Errorf("%s mentions %q", name, x)
			}
		}
	}
	check("schema", string(Schema()))
	ents, _ := os.ReadDir("../../examples")
	for _, e := range ents {
		b, _ := os.ReadFile("../../examples/" + e.Name())
		check("examples/"+e.Name(), string(b))

	}
}
