package main

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/netfw"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
)

func load(t *testing.T, env envSource, args ...string) (*config.Resolved, error) {
	t.Helper()
	fs, f := newFlagSet(&bytes.Buffer{})
	return loadConfig(fs, f, args, env)
}

// gha-scaleset's order: defaults < file < env < flags.
func TestLoadOrder(t *testing.T) {
	cfg := writeConfigExtra(t, "", "maxRunners: 3\nminRunners: 1\n")
	env := fakeEnv("GHA_SCALESET_MAXRUNNERS=5", "GHA_SCALESET_MINRUNNERS=2")
	res, err := load(t, env, "-config", cfg, "--minRunners", "0")
	if err != nil {
		t.Fatal(err)
	}
	if c := res.Profiles[0].Config; c.MaxRunners != 5 || c.MinRunners != 0 || c.DriverValue("token") != "tok" {
		t.Fatalf("max %d min %d", c.MaxRunners, c.MinRunners)
	}
	// no file at all: every key from env/flags
	res, err = load(t, fakeEnv("GHA_SCALESET_URL=https://github.com/x", "GHA_SCALESET_TOKEN=t"))
	if err != nil || res.Profiles[0].Config.URL != "https://github.com/x" {
		t.Fatalf("env only: %v", err)
	}
}

// Every load stage's error stops the load; an unported feature, or
// -profile naming an inactive profile is refused naming it (fail closed).
func TestLoadErrors(t *testing.T) {
	old := config.Unported
	config.Unported = []string{"metrics.exemplars"} // a stand-in: every key is ported
	t.Cleanup(func() { config.Unported = old })
	cfg := writeConfig(t, "")
	for name, tc := range map[string]struct {
		env  envSource
		args []string
		want string
	}{
		"removed flag":   {fakeEnv(), []string{"--runner.cpus", "2"}, "runner.resources.max.cpus"},
		"aux flag":       {fakeEnv(), []string{"--aux.p.logLevel", "x"}, "global"},
		"volume flag":    {fakeEnv(), []string{"--volumes.x.nope", "1"}, "nope"},
		"bad flag":       {fakeEnv(), []string{"-nope"}, "nope"},
		"missing file":   {fakeEnv(), []string{"-config", "/nonexistent"}, "nonexistent"},
		"bad env":        {fakeEnv("GHA_SCALESET_MAXRUNNERS=x"), []string{"-config", cfg}, "MAXRUNNERS"},
		"bad flag value": {fakeEnv(), []string{"-config", cfg, "--maxRunners", "x"}, "maxRunners"},
		"volume env":     {fakeEnv("GHA_SCALESET_VOLUMES_X_NOPE=1"), []string{"-config", cfg}, "NOPE"},
		"aux env":        {fakeEnv("GHA_SCALESET_AUX_P_RUNNER_ALLOWEDRUNTIMES=runc"), []string{"-config", cfg}, "ALLOWEDRUNTIMES"},
		"invalid":        {fakeEnv(), []string{"-config", cfg, "--maxRunners", "-1"}, "maxRunners"},
		"unported":       {fakeEnv(), []string{"-config", cfg, "--metrics.exemplars", "false"}, "metrics.exemplars: not ported"},
		"bad profile":    {fakeEnv(), []string{"-config", cfg, "-profile", "default,nope"}, "unknown or inactive profile(s) nope (active: default)"},
	} {
		if _, err := load(t, tc.env, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want %q, got %v", name, tc.want, err)
		}
	}
}

// -version and -print-schema need no config; -print-config prints the
// resolved one with secrets masked. None of them starts anything.
func TestOneShots(t *testing.T) {
	cfg := writeConfig(t, "")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"version": {[]string{"-version", "--maxRunners", "x"}, version},
		"schema":  {[]string{"-print-schema"}, `"$schema"`},
		"config":  {[]string{"-config", cfg, "-print-config"}, "token=***"},
	} {
		var out bytes.Buffer
		d := testDeps(newEngine())
		d.stdout = &out
		d.newEngine = nil // would panic if reached
		if err := run(context.Background(), tc.args, &bytes.Buffer{}, d); err != nil || !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: %v %q", name, err, out.String())
		}
	}
}

// Without an injected logger, run logs per logLevel/logFormat to stdout,
// deprecations included.
func TestRunLogsPerConfig(t *testing.T) {
	var out bytes.Buffer
	d := testDeps(newEngine())
	d.log, d.stdout = nil, &out
	cfg := writeConfigExtra(t, "", "logFormat: json\nrunner: {idleTimeout: 5m}\n")
	if err := run(context.Background(), []string{"-config", cfg, "-check"}, &bytes.Buffer{}, d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"msg":"deprecated config"`) {
		t.Fatalf("log %q", out.String())
	}
}

func TestStateDir(t *testing.T) {
	ok := func(string, os.FileMode) error { return nil }
	fail := func(string, os.FileMode) error { return errors.New("denied") }
	if d := stateDir(fakeEnv("STATE_DIRECTORY=/run/x"), fail); d != "/run/x" {
		t.Fatalf("systemd: %q", d)
	}
	if d := stateDir(fakeEnv(), ok); d != "/var/lib/sandbox-adapter-gha" {
		t.Fatalf("default: %q", d)
	}
	if d := stateDir(fakeEnv("STATE_DIRECTORY="), fail); d != "" {
		t.Fatalf("none: %q", d)
	}
}

func TestNewLogger(t *testing.T) {
	var b bytes.Buffer
	newLogger(&b, "warn", "text").Info("hidden")
	newLogger(&b, "warn", "text").Warn("shown")
	if s := b.String(); strings.Contains(s, "hidden") || !strings.Contains(s, "msg=shown") {
		t.Fatalf("text %q", s)
	}
	b.Reset()
	newLogger(&b, "debug", "json").Debug("d")
	if !strings.Contains(b.String(), `"msg":"d"`) {
		t.Fatalf("json %q", b.String())
	}
}

// The firewall opens a gateway mirror's port; a private mirror runners
// can't reach stops -setup-network, as do service addresses off the gateway.
func TestHostPorts(t *testing.T) {
	gw := netip.MustParseAddr("10.213.0.1")
	cfg := func(extra string) *config.Config {
		c, err := config.Parse([]byte("url: https://github.com/acme\ntoken: t\n" + extra))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	p, err := hostPorts(cfg("runner: {registryMirror: 'http://10.213.0.1:5000'}\n"), gw, nil)
	if err != nil || !slices.Contains(p, netfw.HostPort{Port: 5000, Proto: "tcp"}) || len(p) != 3 {
		t.Fatalf("mirror port: %v %v", p, err)
	}
	if p, err := hostPorts(cfg("runner: {registryMirror: 'http://10.213.0.1:53'}\n"), gw, nil); err != nil || len(p) != 2 {
		t.Fatalf("port already open: %v %v", p, err)
	}
	if _, err := hostPorts(cfg("runner: {registryMirror: 'http://192.168.9.9:5000'}\n"), gw, nil); err == nil || !strings.Contains(err.Error(), "registryMirror") {
		t.Fatalf("private mirror: %v", err)
	}
	if _, err := hostPorts(cfg("dns: {listen: '10.9.9.9:53'}\n"), gw, nil); err == nil {
		t.Fatal("dns off the gateway")
	}
}
