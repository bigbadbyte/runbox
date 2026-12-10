package main

import (
	"context"
	"log/slog"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/profile"
	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/metrics"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// fakeDriver is the test-only CI driver of the ci_test profile.
type fakeDriver struct{}

func (fakeDriver) Name() string            { return "fake" }
func (fakeDriver) Image() ci.ImageContract { return ci.ImageContract{Contract: "fake/v1"} }
func (fakeDriver) Open(_ context.Context, s ci.PoolSpec) (ci.Pool, error) {
	return &fakePool{spec: s}, nil
}

func init() { ci.Register(fakeDriver{}) }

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
	_ = c.SetDriverValue("token", "t")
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

// RFC 002 acceptance: the ci_test profile runs the daemon end to end over
// the fake driver (opened through the registry, not d.openPool), and its
// metrics carry only its own namespace.
func TestCITestProfileEndToEnd(t *testing.T) {
	withProfile(t, ciTest)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg := writeConfigExtra(t, "https://ci.example/acme", "metrics: {listen: '"+addr+"'}\n")
	e := newEngine()
	e.PutImage(config.DefaultRunnerImage, sandboxtest.Image{ID: "1", Labels: map[string]string{app.LabelContract: "fake/v1"}})
	dp := testDeps(e)
	dp.openPool = nil
	dp.log = slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- run(ctx, []string{"-config", cfg}, &strings.Builder{}, dp) }()
	want := []string{`ci_test_runners_started_total{driver="fake",profile="root",scale_set="acme"}`, `ci_test_host_allocatable{`}
	body := ""
	for range 400 {
		if body = get(addr, "/metrics"); containsAll(body, want) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !containsAll(body, want) {
		t.Fatalf("never saw %q:\n%s", want, body)
	}
	foreign := regexp.MustCompile(`(?m)^[a-z_]+`)
	for _, m := range foreign.FindAllString(body, -1) {
		if !strings.HasPrefix(m, "ci_test_") && !strings.HasPrefix(m, "go_") && !strings.HasPrefix(m, "process_") {
			t.Errorf("series outside ci_test: %s", m)
		}
	}
	if strings.Contains(body, "gha_scaleset") || strings.Contains(body, "GHA_SCALESET") {
		t.Error("gha-scaleset name in the ci_test output")
	}
}
