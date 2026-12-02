package main

import (
	"context"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
	"github.com/bigbadbyte/runbox/adapters/gha/testutil"
)

// oneProfile is c as the only (root) profile.
func oneProfile(c *config.Config) *config.Resolved {
	return &config.Resolved{Profiles: []config.Profile{defProfile(c)}}
}

func defProfile(c *config.Config) config.Profile {
	return config.Profile{ID: config.DefaultProfile, Config: c}
}

const auxYAML = "aux: {big: {name: big, url: https://github.com/acme}}\n"

func resolved(t *testing.T, extra string) *config.Resolved {
	t.Helper()
	res, err := load(t, fakeEnv(), "-config", writeConfigExtra(t, "", extra))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Every profile runs its own scale set over the one hub: each opens its
// pool and starts a runner under its own owner and name prefix.
func TestRunProfiles(t *testing.T) {
	e := newEngine()
	d := testDeps(e)
	var mu sync.Mutex
	var specs []ci.PoolSpec
	d.openPool = func(_ context.Context, s ci.PoolSpec) (ci.Pool, error) {
		mu.Lock()
		specs = append(specs, s)
		mu.Unlock()
		return &fakePool{spec: s}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- run(ctx, []string{"-config", writeConfigExtra(t, "", auxYAML)}, &strings.Builder{}, d) }()
	for range 400 {
		if len(e.Runs()) == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range e.Runs() {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	if len(names) != 2 || !strings.HasPrefix(names[0], "sandbox-gha-big.gha-big.gha-big-") || !strings.HasPrefix(names[1], "sandbox-gha.gha.gha-acme-") {
		t.Fatalf("runs %v", names)
	}
	if len(specs) != 2 || specs[0].Profile != "default" || specs[1].Profile != "big" || specs[1].Name != "big" {
		t.Fatalf("pools %+v", specs)
	}
}

func TestSelectProfiles(t *testing.T) {
	res := resolved(t, auxYAML)
	if err := selectProfiles(res, ""); err != nil || len(res.Profiles) != 2 {
		t.Fatalf("all: %v", err)
	}
	if err := selectProfiles(res, " big "); err != nil || len(res.Profiles) != 1 || res.Profiles[0].ID != "big" {
		t.Fatalf("big: %v %v", err, res.Names())
	}
	if err := selectProfiles(resolved(t, auxYAML), "big,x,y"); err == nil || !strings.Contains(err.Error(), "active: default,big") {
		t.Fatalf("unknown: %v", err)
	}
}

// The firewall opens each profile's service ports once.
func TestAllHostPorts(t *testing.T) {
	gw := netip.MustParseAddr("10.213.0.1")
	res := resolved(t, "registryCache: {enabled: true}\nrunner: {registries: [docker.io]}\n"+
		"aux: {big: {name: big, url: https://github.com/acme, runner: {registries: [docker.io]}}}\n")
	one, err := hostPorts(res.Profiles[0].Config, gw, nil)
	if err != nil {
		t.Fatal(err)
	}
	all, err := allHostPorts(res, gw, nil)
	if err != nil || !slices.Equal(all, one) || len(one) == 0 {
		t.Fatalf("all %v one %v err %v", all, one, err)
	}
	res.Profiles[1].Run.RegistryMirror = "http://10.213.0.1:5000"
	all, _ = allHostPorts(res, gw, nil)
	if !slices.Contains(all, netfw.HostPort{Port: 5000, Proto: "tcp"}) || len(all) != len(one)+1 {
		t.Fatalf("mirror %v", all)
	}
	res.Profiles[1].Run.RegistryMirror = "http://10.0.0.9:5000"
	if _, err := allHostPorts(res, gw, nil); err == nil || !strings.Contains(err.Error(), "profile big") {
		t.Fatalf("bad mirror: %v", err)
	}
}

// -volume-rollback acts on each uri once; a volume no selected profile
// clones is refused; a failed rollback names its profile.
func TestVolumeRollbackProfiles(t *testing.T) {
	be := testutil.NewFakeClone()
	d := cloneDeps(testDeps(newEngine()), be)
	d.geteuid = func() int { return 0 }
	uri := t.TempDir()
	res := resolved(t, cloneYAML(uri)+"aux: {big: {name: big, url: https://github.com/acme, "+
		"volumes: {data: {mountPath: /data, source: {clone: {uri: "+uri+", refresh: {when: [{repo: o/r}]}}}}}}}\n")
	var out strings.Builder
	if err := volumeRollback(res, "data", &out, d); err == nil || !strings.Contains(err.Error(), "profile default") {
		t.Fatalf("no previous base: %v", err)
	}
	if strings.Count(out.String(), "profile ") != 1 {
		t.Fatalf("one uri, once: %q", out.String())
	}
	for _, s := range []string{"active", "previous"} {
		if err := be.Snapshot("", filepath.Join(uri, s), false); err != nil {
			t.Fatal(err)
		}
	}
	if err := volumeRollback(res, "data", &out, d); err != nil {
		t.Fatal(err)
	}
	if err := volumeRollback(res, "nope", &out, d); err == nil || !strings.Contains(err.Error(), "not a cloned volume") {
		t.Fatalf("unknown: %v", err)
	}
}

// A profile's storage that can't be set up stops its scaler's build.
func TestRunnerStorageErrors(t *testing.T) {
	d := testDeps(newEngine())
	var o scaler.Options
	res := resolved(t, "volumes: {repo: {hostPath: "+t.TempDir()+"}}\n")
	if err := runnerStorage(res.Profiles[0], &fakePool{}, &o, nil, d); err == nil || !strings.Contains(err.Error(), "need root") {
		t.Fatalf("job volumes: %v", err)
	}
	res = resolved(t, "runner: {resources: {max: {diskMB: 1024}}}\n")
	if err := runnerStorage(res.Profiles[0], &fakePool{}, &o, nil, d); err == nil || !strings.Contains(err.Error(), "diskMB") {
		t.Fatalf("disk: %v", err)
	}
}
