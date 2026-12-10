package config

import (
	"bytes"
	"flag"
	"strings"
	"testing"
)

// RFC 002: a profile's own env prefix replaces GHA_SCALESET_ in env names,
// env parsing and every help text.
func withEnvPrefix(t *testing.T, p string) {
	t.Helper()
	if err := SetEnvPrefix(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetEnvPrefix(DefaultEnvPrefix) })
}

func TestSetEnvPrefixRejects(t *testing.T) {
	for _, p := range []string{"", "citest_", "CITEST", "1X_", "C-T_"} {
		if err := SetEnvPrefix(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	if EnvPrefix() != DefaultEnvPrefix {
		t.Fatalf("prefix changed on error: %s", EnvPrefix())
	}
}

func TestEnvPrefixNames(t *testing.T) {
	withEnvPrefix(t, "CITEST_")
	if got := EnvName("app.clientID"); got != "CITEST_APP_CLIENTID" {
		t.Fatal(got)
	}
	for _, o := range options {
		if n := EnvName(o.key); !strings.HasPrefix(n, "CITEST_") {
			t.Errorf("%s: %s", o.key, n)
		}
	}
}

func TestEnvPrefixParsing(t *testing.T) {
	withEnvPrefix(t, "CITEST_")
	env := map[string]string{"CITEST_MAXRUNNERS": "7", "GHA_SCALESET_MINRUNNERS": "3",
		"CITEST_RUNNER_MAXLIFETIME": "2h"}
	c := Default()
	if err := ApplyEnv(c, func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
		t.Fatal(err)
	}
	if c.MaxRunners != 7 || c.MinRunners != Default().MinRunners {
		t.Fatalf("max %d min %d", c.MaxRunners, c.MinRunners)
	}
	ae, err := AuxEnv([]string{"CITEST_AUX_P_MAXRUNNERS=2", "GHA_SCALESET_AUX_Q_MAXRUNNERS=2", "CITEST_AUX_P_RUNNER_IDLETIMEOUT=3m"})
	if err != nil || len(ae) != 2 || ae[0].Profile != "p" {
		t.Fatalf("%v %+v", err, ae)
	}
	if _, err := AuxEnv([]string{"CITEST_RUNNER_CPUS=2"}); err == nil || !strings.Contains(err.Error(), "CITEST_RUNNER_RESOURCES_MAX_CPUS") {
		t.Fatalf("removed key: %v", err)
	}
	ve, err := RootVolumeEnv([]string{"CITEST_VOLUMES_CI_HOSTPATH=/opt/t", "GHA_SCALESET_VOLUMES_X_HOSTPATH=/x"})
	if err != nil || len(ve) != 1 {
		t.Fatalf("%v %+v", err, ve)
	}
}

func TestEnvPrefixHelp(t *testing.T) {
	withEnvPrefix(t, "CITEST_")
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	Flags(fs)
	var b bytes.Buffer
	fs.SetOutput(&b)
	fs.PrintDefaults()
	for name, s := range map[string]string{"flags": b.String(), "schema": string(Schema()),
		"profiles": ProfileRulesHelp(), "volumes": VolumesHelp()} {
		if strings.Contains(s, "GHA_SCALESET") {
			t.Errorf("%s mentions GHA_SCALESET", name)
		}
	}
	if !strings.Contains(b.String(), "CITEST_") {
		t.Fatal("flags help lost the env names")
	}
}
