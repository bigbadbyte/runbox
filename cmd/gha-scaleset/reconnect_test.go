package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/netfw"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/testutil"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/ci"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
)

// flappyPool: each Run delivers demand=1 and a JobStarted for the first runner,
// then fails (session drop) until the last session, which blocks until ctx ends.
type flappyPool struct {
	mu       sync.Mutex
	rt       *testutil.Fake
	sessions int
	drops    int // sessions that fail
	n        int
}

func (f *flappyPool) Info() ci.PoolInfo                      { return ci.PoolInfo{} }
func (f *flappyPool) Accept(context.Context, []string) error { return nil }
func (f *flappyPool) Revoke(context.Context, string) error   { return nil }
func (f *flappyPool) Delete(context.Context) error           { return nil }
func (f *flappyPool) Register(_ context.Context, name string) (ci.Registration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	return ci.Registration{ID: name, Env: map[string]string{"X": "y"}}, nil
}
func (f *flappyPool) Run(ctx context.Context, h ci.Handler) error {
	f.mu.Lock()
	f.sessions++
	n := f.sessions
	f.mu.Unlock()
	if err := h.HandleEvent(ctx, ci.Event{Demand: 1}); err != nil {
		return err
	}
	if len(f.rt.Started) > 0 {
		_ = h.HandleEvent(ctx, ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: f.rt.Started[0].Name}}})
	}
	if n <= f.drops {
		return errors.New("session dropped")
	}
	<-ctx.Done()
	return ctx.Err()
}

// The real daemon loop (runProfile): session drops while a job runs must not
// add budget slots or start extra runners (rfc GHA-004).
func TestRunProfileReconnectsKeepBudget(t *testing.T) {
	sessionBackoff = time.Millisecond
	t.Cleanup(func() { sessionBackoff = 5 * time.Second })
	rt := testutil.NewFake()
	pool := &flappyPool{rt: rt, drops: 3}
	budget := scaler.NewBudget(1)
	var p config.Profile
	p.ID = "default"
	p.Config = config.Default()
	p.Config.Name = "ci"
	p.Config.MaxRunners = 1
	p.Config.Run.NamePrefix = "gha-default-"
	p.Config.Volumes = config.VolumesConfig{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		d := &daemon{log: slog.New(slog.DiscardHandler), shared: shared{budget: budget}}
		done <- d.runProfile(ctx, rt, readyProfile{p: p, pool: pool, log: d.log}, nil, nil)
	}()
	deadline := time.After(5 * time.Second)
	for {
		pool.mu.Lock()
		s := pool.sessions
		pool.mu.Unlock()
		if s >= 4 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("only %d sessions", s)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if rt.Count() != 1 || budget.Used() != 1 {
		t.Fatalf("after 3 session drops: containers=%d budget=%d, want 1/1", rt.Count(), budget.Used())
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("runProfile: %v", err)
	}
	if rt.Count() != 1 {
		t.Fatalf("busy runner must survive shutdown, containers=%d", rt.Count())
	}
}

func TestUnreachableFor(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("as root")
	}
	d := t.TempDir()
	_ = os.Chmod(filepath.Dir(d), 0o755)
	_ = os.Chmod(d, 0o755)
	bin := d + "/sub/gha"
	_ = os.MkdirAll(d+"/sub", 0o755)
	_ = os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755)
	if got := unreachableFor(bin, "nobody"); got != "" {
		t.Fatalf("reachable binary reported blocked at %s", got)
	}
	_ = os.Chmod(d+"/sub", 0o750)
	if got := unreachableFor(bin, "nobody"); got != d+"/sub" {
		t.Fatalf("want blocked at %s, got %q", d+"/sub", got)
	}
}

// registry-cache-storage must see its -config (regression: the subcommand
// was stripped twice, dropping "-config" and reading no config at all).
func TestStorageSubcommandReadsConfig(t *testing.T) {
	if os.Getenv("GHA_TEST_SUBPROC") == "1" {
		os.Args = []string{"gha-scaleset", "registry-cache-storage", "-owner", "nobody", "-config", os.Getenv("GHA_TEST_CFG")}
		main()
		return
	}
	d := t.TempDir()
	cfg := filepath.Join(d, "c.yaml")
	_ = os.WriteFile(cfg, []byte("url: https://github.com/x\nname: t\ntoken: x\nrunner: {image: i, registries: [docker.io]}\nregistryCache: {enabled: true, dir: "+d+"/c, storage: {limit: 1GiB}}\n"), 0o600)
	cmd := exec.Command(os.Args[0], "-test.run=^TestStorageSubcommandReadsConfig$")
	cmd.Env = append(os.Environ(), "GHA_TEST_SUBPROC=1", "GHA_TEST_CFG="+cfg)
	out, _ := cmd.CombinedOutput()
	if strings.Contains(string(out), "must be a full GitHub URL") {
		t.Fatalf("config not read:\n%s", out)
	}
	// as non-root it must stop at the root check, i.e. after loading the config
	if os.Getuid() != 0 && !strings.Contains(string(out), "must run as root") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestCacheHostPorts(t *testing.T) {
	res := &config.Resolved{}
	res.RegistryCache.Enabled = true
	res.RegistryCache.Listen = "10.213.0.1:5500"
	p1 := config.Profile{ID: "default"}
	p1.Config = config.Default()
	p1.Config.Run.RegistryMirror = "http://10.213.0.1:5000" // legacy mirror on the bridge IP
	p2 := config.Profile{ID: "x"}
	p2.Config = config.Default()
	p2.Config.Run.RegistryMirror = "https://mirror.example.com:5001" // elsewhere: no host port
	res.Profiles = []config.Profile{p1, p2}
	if got := fmt.Sprint(cacheHostPorts(res, "10.213.0.1")); got != "[5000 5500]" {
		t.Fatalf("host ports: %s", got)
	}
	res.RegistryCache.Enabled = false
	res.Profiles = nil
	if got := cacheHostPorts(res, "10.213.0.1"); len(got) != 0 {
		t.Fatalf("no cache, no mirror: %v", got)
	}
}

func TestCheckRunnerEndpoints(t *testing.T) {
	h := netfw.Host{Network: "gha-ci", Subnet: netip.MustParsePrefix("10.214.5.0/24"), Gateway: netip.MustParseAddr("10.214.5.1")}
	mk := func(listen, mirror string) *config.Resolved {
		res := &config.Resolved{}
		if listen != "" {
			res.RegistryCache.Enabled, res.RegistryCache.Listen = true, listen
		}
		p := config.Profile{ID: "default"}
		p.Config = config.Default()
		p.Config.Run.RegistryMirror = mirror
		res.Profiles = []config.Profile{p}
		return res
	}
	// config copied from bbb-invoices to a host whose runner net is 10.214.5.0/24
	if err := checkRunnerEndpoints(mk("10.213.0.1:5500", ""), h, nil); err == nil || !strings.Contains(err.Error(), "10.214.5.1") {
		t.Fatalf("wrong cache IP accepted: %v", err)
	}
	if err := checkRunnerEndpoints(mk("10.214.5.1:5500", ""), h, nil); err != nil {
		t.Fatal(err)
	}
	if err := checkRunnerEndpoints(mk("", "http://10.213.0.1:5000"), h, nil); err == nil {
		t.Fatal("unreachable private mirror accepted")
	}
	al, _ := netfw.ParseAllowList([]string{"10.213.0.1:5000"}, h.Subnet)
	if err := checkRunnerEndpoints(mk("", "http://10.213.0.1:5000"), h, al); err != nil {
		t.Fatalf("allowed mirror refused: %v", err)
	}
	for _, ok := range []string{"http://10.214.5.1:5000", "https://mirror.gcr.io"} {
		if err := checkRunnerEndpoints(mk("", ok), h, nil); err != nil {
			t.Fatalf("%s refused: %v", ok, err)
		}
	}
}

func TestCacheRulesFromConfig(t *testing.T) {
	d := func(x time.Duration) *config.Duration { return &config.Duration{Duration: x} }
	f := false
	gc := config.RegistryCacheConfig{StaleOnError: true, StaleMaxAge: config.Duration{Duration: 168 * time.Hour},
		UpstreamTimeout: config.Duration{Duration: 30 * time.Second}}
	gc.Eviction.MaxAge = config.Duration{Duration: 720 * time.Hour}
	gc.Rules = []config.CacheRule{
		{Match: `^docker\.io/`, Eviction: &config.RuleEviction{MaxAge: d(24 * time.Hour)}, StaleOnError: &f},
		{Match: `^ghcr\.io/`, Eviction: &config.RuleEviction{Pin: true}, UpstreamTimeout: d(5 * time.Second)},
		{Match: `^docker\.io/`, Eviction: &config.RuleEviction{MaxAge: d(time.Hour)}, StaleMaxAge: d(48 * time.Hour)},
	}
	r := cacheRules(gc)
	if s := r.For("docker.io/x/y"); s.MaxAge != 24*time.Hour || s.StaleOnError || s.UpstreamTimeout != 30*time.Second {
		t.Fatalf("docker rule: %+v", s)
	}
	if s := r.For("ghcr.io/o/a"); !s.Pin || s.UpstreamTimeout != 5*time.Second || !s.StaleOnError {
		t.Fatalf("ghcr rule: %+v", s)
	}
	if s := r.For("quay.io/x"); s.MaxAge != 720*time.Hour || s.Rule != "default" {
		t.Fatalf("default: %+v", s)
	}
	w := strings.Join(ruleWarnings(gc), "\n")
	if !strings.Contains(w, "rules[2]") || !strings.Contains(w, "never applies") {
		t.Fatalf("shadowed rule not warned: %s", w)
	}
	gc.Rules = []config.CacheRule{{Match: "x", Eviction: &config.RuleEviction{MaxAge: d(24 * time.Hour)}, StaleMaxAge: d(72 * time.Hour)}}
	if w := strings.Join(ruleWarnings(gc), "\n"); !strings.Contains(w, "effective outage window is 24h") {
		t.Fatalf("staleMaxAge > maxAge not warned: %q", w)
	}
}

// examples/07-flags-and-env-only.sh must parse: run it with -print-config
// against this binary (the YAML examples are checked in internal/config).
func TestFlagsExampleParses(t *testing.T) {
	if os.Getenv("GHA_TEST_SUBPROC_07") == "1" {
		os.Args = append([]string{"gha-scaleset"}, strings.Fields(os.Getenv("GHA_TEST_ARGS"))...)
		os.Args = append(os.Args, "--registryCache.rules", os.Getenv("GHA_TEST_RULES"), "-print-config")
		main()
		return
	}
	b, err := os.ReadFile("../../examples/07-flags-and-env-only.sh")
	if err != nil {
		t.Fatal(err)
	}
	// collect the flags after "exec gha-scaleset"
	var args []string
	rules := ""
	in := false
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(l), "\\"))
		if strings.HasPrefix(l, "exec gha-scaleset") {
			in = true
			continue
		}
		if !in || l == "" || l == `"$@"` {
			continue
		}
		if strings.HasPrefix(l, "--registryCache.rules ") {
			rules = strings.Trim(strings.TrimPrefix(l, "--registryCache.rules "), "'")
			continue
		}
		args = append(args, strings.Fields(l)...)
	}
	d := t.TempDir()
	key := filepath.Join(d, "app.pem")
	_ = os.WriteFile(key, []byte("-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----\n"), 0o600)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFlagsExampleParses$")
	cmd.Env = append(os.Environ(), "GHA_TEST_SUBPROC_07=1", "GHA_TEST_ARGS="+strings.Join(args, " "), "GHA_TEST_RULES="+rules,
		"GHA_SCALESET_APP_PRIVATEKEYFILE="+key)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("example 07 does not parse: %v\n%s", err, out)
	}
	for _, want := range []string{"registryCache.enabled=true", "user=gha-scaleset", `"maxAge":"24h0m0s"`, "runner.registries=docker.io,ghcr.io"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("example 07 -print-config lacks %q", want)
		}
	}
}
