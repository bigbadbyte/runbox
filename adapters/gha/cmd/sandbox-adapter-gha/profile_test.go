package main

import (
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/profile"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

var ciTest = profile.Profile{Binary: "ci-test", MetricNS: "ci_test", EnvPrefix: "CITEST_", LabelPrefix: "io.example.ci.",
	PhasesFile: "/run/ci-phases", NamePrefix: "ci-", DefaultDriver: "fake"}

func withProfile(t *testing.T, p profile.Profile) {
	t.Helper()
	if err := applyProfile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := applyProfile(profile.GitHub); err != nil {
			t.Fatal(err)
		}
	})
}

func TestApplyProfile(t *testing.T) {
	withProfile(t, ciTest)
	got := []string{config.EnvName("maxRunners"), app.LabelContract, app.LabelRuntimes, app.LabelRunnerVersion,
		scaler.PhasesFile, jobvol.EnvMounts, envDocFile, instanceEnv}
	want := []string{"CITEST_MAXRUNNERS", "io.example.ci.contract", "io.example.ci.runtimes", "io.example.ci.runner-version",
		"/run/ci-phases", "CITEST_JOB_MOUNTS", "CITEST_CONFIG_DOC", "CITEST_INSTANCE"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %s, want %s", got[i], want[i])
		}
	}
	c := config.Default()
	c.URL = "https://github.com/o"
	c.Token = "t"
	res, err := config.ResolveFor(config.CapabilitiesFor("linux"), c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if np := res.Profiles[0].Run.NamePrefix; !strings.HasPrefix(np, "ci-") {
		t.Fatalf("name prefix %s", np)
	}
	reg := metrics.NewRegistry("1", metrics.Options{Namespace: prof.MetricNS})
	if reg.Options().Namespace != "ci_test" {
		t.Fatal(reg.Options())
	}
}

func TestApplyProfileInvalid(t *testing.T) {
	bad := ciTest
	bad.EnvPrefix = "citest"
	if err := applyProfile(bad); err == nil {
		t.Fatal("invalid profile accepted")
	}
	if prof != profile.GitHub || config.EnvPrefix() != config.DefaultEnvPrefix {
		t.Fatal("state changed on error")
	}
	saved := prof
	prof = bad
	defer func() { prof = saved }()
	if err := run(t.Context(), nil, nil, deps{}); err == nil || !strings.Contains(err.Error(), "profile") {
		t.Fatalf("run: %v", err)
	}
}
