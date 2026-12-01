package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/internal/config"
)

func TestParseMode(t *testing.T) {
	for _, c := range []struct {
		args []string
		want mode
		rest []string
	}{
		{nil, mode{storageOwner: "runbox-registry-cache"}, nil},
		{[]string{"-config", "x"}, mode{storageOwner: "runbox-registry-cache"}, []string{"-config", "x"}},
		{[]string{"registry-cache", "-config", "x"}, mode{cache: true, storageOwner: "runbox-registry-cache"}, []string{"-config", "x"}},
		{[]string{"gateway", "-config", "x"}, mode{cache: true, storageOwner: "runbox-registry-cache"}, []string{"-config", "x"}},
		{[]string{"registry-cache-storage", "-owner", "cache", "-config", "x"},
			mode{cache: true, storage: true, storageOwner: "cache"}, []string{"-config", "x"}},
		{[]string{"registry-cache-storage", "-config", "x"},
			mode{cache: true, storage: true, storageOwner: "runbox-registry-cache"}, []string{"-config", "x"}},
		{[]string{"registry-cache-config", "-config", "x", "-key", "registryCache.dir"},
			mode{cache: true, storageOwner: "runbox-registry-cache", cacheKey: "registryCache.dir"}, []string{"-config", "x"}},
		{[]string{"gateway-config", "-key", "gateway.dir"},
			mode{cache: true, storageOwner: "runbox-registry-cache", cacheKey: "gateway.dir"}, nil},
		{[]string{"registry-cache-config", "-key"}, // no value: kept as an arg
			mode{cache: true, storageOwner: "runbox-registry-cache"}, []string{"-key"}},
	} {
		m, rest := parseMode(c.args)
		if m != c.want || !reflect.DeepEqual(rest, c.rest) {
			t.Errorf("%q: got %+v %q, want %+v %q", c.args, m, rest, c.want, c.rest)
		}
	}
}

func TestUsageListsModesAndRules(t *testing.T) {
	fs, _ := newFlagSet()
	var b bytes.Buffer
	fs.SetOutput(&b)
	fs.Usage()
	for _, want := range []string{"registry-cache-storage", "registry-cache-config", "GLOBAL - set at the root only",
		"-print-schema", "-runner.resources.max.cpus", "Platform:"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}

func TestSelectProfiles(t *testing.T) {
	res := func() *config.Resolved {
		return &config.Resolved{Profiles: []config.Profile{{ID: "default"}, {ID: "acme"}, {ID: "gloss"}}}
	}
	r := res()
	if err := selectProfiles(r, ""); err != nil || len(r.Profiles) != 3 {
		t.Fatalf("empty -profile keeps all: %v %d", err, len(r.Profiles))
	}
	r = res()
	if err := selectProfiles(r, "gloss, default"); err != nil || len(r.Profiles) != 2 || r.Profiles[0].ID != "default" {
		t.Fatalf("selection keeps config order: %v %+v", err, r.Profiles)
	}
	r = res()
	if err := selectProfiles(r, "acme,nope"); err == nil || !strings.Contains(err.Error(), "nope") || !strings.Contains(err.Error(), "active: default,acme,gloss") {
		t.Fatalf("unknown profile must be named with the active ones: %v", err)
	}
}

// loadConfig: precedence file < env < flags, aux profiles, version/schema
// short-circuit before any config is read.
func TestLoadConfig(t *testing.T) {
	key := writeTestKey(t)
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "c.yaml")
	_ = os.WriteFile(cfgFile, []byte("url: https://github.com/o\nname: fromfile\nmaxRunners: 3\n"+
		"app: {clientID: Iv1.x, installationID: 1, privateKeyFile: "+key+"}\n"+
		"aux: {acme: {url: https://github.com/acme, name: acme-ci}}\n"), 0o600)
	t.Setenv("GHA_SCALESET_MAXRUNNERS", "5")
	load := func(args ...string) (*config.Resolved, *cliFlags, error) {
		fs, f := newFlagSet()
		fs.Init("t", flag.ContinueOnError)
		res, err := loadConfig(fs.Parse, f, args, false)
		return res, f, err
	}
	res, _, err := load("-config", cfgFile, "--name", "fromflag", "--aux.acme.maxRunners", "2")
	if err != nil {
		t.Fatal(err)
	}
	if res.GlobalMax != 5 || len(res.Profiles) != 2 {
		t.Fatalf("env over file: max=%d profiles=%d", res.GlobalMax, len(res.Profiles))
	}
	if res.Profiles[0].Config.Name != "fromflag" || res.Profiles[1].MaxRunners != 2 {
		t.Fatalf("flags over env / aux flag: %q %d", res.Profiles[0].Config.Name, res.Profiles[1].MaxRunners)
	}
	if res, f, err := load("-version"); res != nil || err != nil || !*f.showVersion {
		t.Fatalf("-version must not load config: %v %v", res, err)
	}
	if _, _, err := load("--runner.cpus", "2"); err == nil || !strings.Contains(err.Error(), "runner.resources.max.cpus") {
		t.Fatalf("removed flag must name the replacement: %v", err)
	}
	if _, _, err := load("-config", filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("missing config file must fail")
	}
}

func writeTestKey(t *testing.T) string {
	t.Helper()
	// a syntactically valid PEM block is enough for loading (not used to sign)
	p := filepath.Join(t.TempDir(), "k.pem")
	_ = os.WriteFile(p, []byte(testPEM), 0o600)
	return p
}

const testPEM = "-----BEGIN RSA PRIVATE KEY-----\nx\n-----END RSA PRIVATE KEY-----\n"
