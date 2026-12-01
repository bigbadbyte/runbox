package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/hostsvc"
	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup"
	"github.com/bigbadbyte/runbox/adapters/gha/slices"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// fakePool is a CI pool whose session blocks until ctx ends.
type fakePool struct {
	spec     ci.PoolSpec
	capacity atomic.Int64 // last advertised capacity
	deleted  atomic.Bool
	delErr   error
}

func (p *fakePool) Info() ci.PoolInfo { return ci.PoolInfo{Driver: "github", Name: p.spec.Name} }
func (p *fakePool) Run(ctx context.Context, h ci.Handler) error {
	if err := h.HandleEvent(ctx, ci.Event{Demand: 1}); err != nil {
		return err
	}
	if ad, ok := h.(ci.CapacityAdvertiser); ok { // as the github driver does
		p.capacity.Store(int64(ad.Capacity()))
	}
	<-ctx.Done()
	return ctx.Err()
}
func (p *fakePool) Accept(context.Context, []string) error { return nil }
func (p *fakePool) Register(_ context.Context, n string) (ci.Registration, error) {
	return ci.Registration{ID: n, Env: map[string]string{"ACTIONS_RUNNER_INPUT_JITCONFIG": "jit"}}, nil
}
func (p *fakePool) Revoke(context.Context, string) error { return nil }
func (p *fakePool) Delete(context.Context) error         { p.deleted.Store(true); return p.delErr }

func writeConfig(t *testing.T, url string) string {
	t.Helper()
	return writeConfigExtra(t, url, "")
}

func writeConfigExtra(t *testing.T, url, extra string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	if url == "" {
		url = "https://github.com/acme"
	}
	doc := "url: " + url + "\nname: acme\ntoken: tok\n" + extra
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func newEngine() *sandboxtest.Engine {
	return &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc"}}
}

// fakeEnv is a process environment of kv pairs.
func fakeEnv(kv ...string) envSource {
	return envSource{
		lookup: func(k string) (string, bool) {
			for _, e := range kv {
				if v, ok := strings.CutPrefix(e, k+"="); ok {
					return v, true
				}
			}
			return "", false
		},
		environ: func() []string { return kv },
	}
}

func testDeps(e *sandboxtest.Engine) deps {
	return deps{
		newEngine: func() (engine.Engine, error) { return e, nil },
		env:       fakeEnv(),
		mkdir:     func(string, os.FileMode) error { return errors.New("read-only") },
		stdout:    io.Discard,
		openPool:  func(_ context.Context, s ci.PoolSpec) (ci.Pool, error) { return &fakePool{spec: s}, nil },
		log:       slog.New(slog.DiscardHandler),
		newLinks:  func() (app.Nets, error) { return fakeNets{}, nil },
		hostDNS:   func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.0.2.53")} },
		controls:  func(*config.Config) app.Controls { return (&fakeSvc{}).controls() },
		stageDir:  "/nonexistent/stage",
		privs:     privs{geteuid: func() int { return 1000 }, isChild: func() bool { return false }},
	}
}

// fakeSvc stands in for the registry cache and the DNS forwarder.
type fakeSvc struct {
	mu        sync.Mutex
	announced []map[string]hostsvc.Listen
	dnsSyncs  int
}

func (f *fakeSvc) Register(context.Context, string) error   { return nil }
func (f *fakeSvc) Unregister(context.Context, string) error { return nil }
func (f *fakeSvc) Sync(context.Context, []string) error     { return nil }

type fakeDNS struct{ f *fakeSvc }

func (d fakeDNS) Sync(context.Context, map[netip.Addr]hostsvc.DNSClient) error {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	d.f.dnsSyncs++
	return nil
}

func (f *fakeSvc) controls() app.Controls {
	return app.Controls{Cache: f, CacheReg: f, DNS: fakeDNS{f}, Announce: func(_ context.Context, t map[string]hostsvc.Listen) map[string]error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.announced = append(f.announced, t)
		return nil
	}}
}

func TestCheck(t *testing.T) {
	var out strings.Builder
	if err := run(context.Background(), []string{"-config", writeConfig(t, ""), "-check"}, &out, testDeps(newEngine())); err != nil {
		t.Fatal(err)
	}
	if out.String() != "ok: acme\n" {
		t.Fatalf("out %q", out.String())
	}
}

// A full run starts one runner container under sysbox-runc with the image
// entrypoint; on shutdown the young idle runner is left for the next
// process (its job may be in flight).
func TestRunStartsRunner(t *testing.T) {
	e := newEngine()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- run(ctx, []string{"-config", writeConfig(t, "")}, &strings.Builder{}, testDeps(e)) }()
	for range 400 {
		if len(e.Runs()) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	runs := e.Runs()
	if len(runs) != 1 {
		t.Fatalf("runs %d", len(runs))
	}
	c := runs[0]
	if c.Runtime != "sysbox-runc" || c.Network != "gha-ci" || c.Init[0] != "/usr/bin/tini" || !strings.HasPrefix(c.Name, "sandbox-gha.gha.gha-acme-") {
		t.Fatalf("container %+v", c)
	}
	if left, _ := e.List(context.Background(), map[string]string{}); len(left) != 1 || !left[0].Running {
		t.Fatalf("young runner not left running: %+v", left)
	}
}

func TestRunErrors(t *testing.T) {
	bg := context.Background()
	if err := run(bg, []string{"-nope"}, &strings.Builder{}, testDeps(newEngine())); err == nil {
		t.Fatal("bad flag")
	}
	if err := run(bg, []string{"-config", "/nonexistent"}, &strings.Builder{}, testDeps(newEngine())); err == nil {
		t.Fatal("missing config")
	}
	cfg := writeConfig(t, "")
	d := testDeps(newEngine())
	d.newEngine = func() (engine.Engine, error) { return nil, errors.New("no docker") }
	if err := run(bg, []string{"-config", cfg}, &strings.Builder{}, d); err == nil || !strings.Contains(err.Error(), "no docker") {
		t.Fatalf("engine: %v", err)
	}
	bad := &sandboxtest.Engine{RuntimeList: []string{"runc"}}
	if err := run(bg, []string{"-config", cfg}, &strings.Builder{}, testDeps(bad)); err == nil || !strings.Contains(err.Error(), "preflight") {
		t.Fatalf("preflight: %v", err)
	}
	d = testDeps(newEngine())
	d.openPool = nil
	// The real driver: Open needs no network for the default runner group.
	var out strings.Builder
	if err := run(bg, []string{"-config", writeConfig(t, "http://127.0.0.1:1/acme"), "-check"}, &out, d); err != nil || out.String() != "ok: acme\n" {
		t.Fatalf("github driver: %q %v", out.String(), err)
	}
}

func TestRealMain(t *testing.T) {
	if code := realMain([]string{"-config", "/nonexistent"}, nil); code != 1 {
		t.Fatalf("code %d", code)
	}
	if code := realMain([]string{"-config", writeConfigExtra(t, "", "runner: {priority: 5}\n"), "-check"}, dockerEngine); code != 1 {
		t.Fatalf("unported key: code %d", code)
	}
}

func TestNewHubErrors(t *testing.T) {
	bg := context.Background()
	d := testDeps(newEngine())
	d.newEngine = func() (engine.Engine, error) { return nil, nil }
	if err := run(bg, []string{"-config", writeConfig(t, "")}, &strings.Builder{}, d); err == nil {
		t.Fatal("nil engine: want error")
	}
	e := newEngine()
	e.Errs = map[string]error{"list": errors.New("daemon restarting")}
	err := run(bg, []string{"-config", writeConfig(t, "")}, &strings.Builder{}, testDeps(e))
	if err == nil || !strings.Contains(err.Error(), "daemon restarting") {
		t.Fatalf("adopt error: %v", err)
	}
}

// With metrics.listen set, the endpoint serves the scaler's series and turns
// ready after adoption; a taken address fails the start.
func TestRunServesMetrics(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	bg := context.Background()
	if err := run(bg, []string{"-config", writeConfigExtra(t, "", "metrics: {listen: '"+addr+"'}\n")}, &strings.Builder{},
		testDeps(newEngine())); err == nil || !strings.Contains(err.Error(), "metrics") {
		t.Fatalf("taken address: %v", err)
	}
	_ = ln.Close()
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error)
	cfg := writeConfigExtra(t, "", "metrics: {listen: '"+addr+"'}\n")
	go func() { done <- run(ctx, []string{"-config", cfg}, &strings.Builder{}, testDeps(newEngine())) }()
	want := `gha_scaleset_runners_started_total{driver="github",profile="root",scale_set="acme"} 1`
	ok := false
	for range 400 {
		if ok = strings.Contains(get(addr, "/metrics"), want) && get(addr, "/readyz") == "ready\n"; ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("never saw %s and ready", want)
	}
}

func get(addr, path string) string {
	resp, err := http.Get("http://" + addr + path)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// fakeNets is an engine with the runner network already there.
type fakeNets struct{}

func (fakeNets) Inspect(context.Context, string) (netsetup.Network, bool, error) {
	return netsetup.Network{Subnet: "10.213.0.0/24", Gateway: "10.213.0.1", Bridge: "br-gha-ci"}, true, nil
}
func (fakeNets) Subnets(context.Context) ([]string, error) { return nil, nil }
func (fakeNets) Create(context.Context, netfw.Host) error  { return nil }
func (fakeNets) ContainerIP(context.Context, string, string) (netip.Addr, error) {
	return netip.MustParseAddr("10.213.0.2"), nil
}

// -setup-network installs both chains through iptables and never starts
// the hub; -setup-network -check only reads.
func TestSetupNetwork(t *testing.T) {
	bg := context.Background()
	var cmds []string
	d := testDeps(newEngine())
	d.newEngine = func() (engine.Engine, error) { return nil, errors.New("hub must not start") }
	d.newNets = func() (netsetup.Networks, error) { return fakeNets{}, nil }
	d.host = netsetup.Host{
		DNS:    func(in *netfw.Inputs) { in.ResolvConf = "nameserver 192.0.2.53\n" },
		Routes: func() []string { return nil }, Addrs: func() []string { return nil },
	}
	d.iptables = func(args ...string) (string, error) {
		cmds = append(cmds, strings.Join(args, " "))
		if args[0] == "-D" || args[0] == "-S" {
			return "", errors.New("absent")
		}
		return "", nil
	}
	cfg := writeConfigExtra(t, "", "network: {allow: ['192.168.1.5:443']}\n")
	if err := run(bg, []string{"-config", cfg, "-setup-network"}, &strings.Builder{}, d); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(cmds, "\n")
	for _, want := range []string{"-I DOCKER-USER 1 -i br-gha-ci -j GHA-CI", "-I INPUT 1 -i br-gha-ci -j GHA-CI-IN", "-d 192.168.1.5/32 -p tcp --dport 443",
		"-A GHA-CI-IN -d 10.213.0.1 -p udp --dport 53 -j RETURN", "-A GHA-CI-IN -d 10.213.0.1 -p tcp --dport 53 -j RETURN"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	cmds = nil
	if err := run(bg, []string{"-config", cfg, "-setup-network", "-check"}, &strings.Builder{}, d); err == nil {
		t.Fatal("check passed against an empty iptables")
	}
	for _, c := range cmds {
		if !strings.HasPrefix(c, "-S") && !strings.HasPrefix(c, "-C") {
			t.Fatalf("check changed rules: %s", c)
		}
	}
	d.newNets = func() (netsetup.Networks, error) { return nil, errors.New("no docker") }
	if err := run(bg, []string{"-config", cfg, "-setup-network"}, &strings.Builder{}, d); err == nil || !strings.Contains(err.Error(), "no docker") {
		t.Fatalf("engine error: %v", err)
	}
	if n, err := dockerNets(); err != nil || n == nil {
		t.Fatalf("dockerNets: %v", err)
	}
	if n, err := (deps{}).links(); err != nil || n == nil {
		t.Fatalf("links: %v", err)
	}
	off := writeConfigExtra(t, "", "dns: {listen: '10.9.9.9:53'}\n")
	d.newNets = func() (netsetup.Networks, error) { return fakeNets{}, nil }
	if err := run(bg, []string{"-config", off, "-setup-network"}, &strings.Builder{}, d); err == nil || !strings.Contains(err.Error(), "dns.listen") {
		t.Fatalf("listen off the gateway: %v", err)
	}
}

// With the cache on, a run announces both services' addresses, registers
// the runner's IP with the forwarder, and fails to start when the runner
// network can't be read.
func TestRunHostServices(t *testing.T) {
	bg := context.Background()
	cfg := writeConfigExtra(t, "", "runner: {registries: [docker.io]}\nregistryCache: {enabled: true}\n")
	f := &fakeSvc{}
	d := testDeps(newEngine())
	d.controls = func(*config.Config) app.Controls { return f.controls() }
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error)
	go func() { done <- run(ctx, []string{"-config", cfg}, &strings.Builder{}, d) }()
	ok := false
	for range 400 {
		f.mu.Lock()
		ok = len(f.announced) > 0 && len(f.announced[0]) == 2 && f.dnsSyncs > 0
		f.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("services never told: %+v", f.announced)
	}
	d.newLinks = func() (app.Nets, error) { return nil, errors.New("no docker") }
	if err := run(bg, []string{"-config", cfg}, &strings.Builder{}, d); err == nil || !strings.Contains(err.Error(), "no docker") {
		t.Fatalf("links error: %v", err)
	}
	host := writeConfigExtra(t, "", "dns: {enabled: false}\n")
	if err := run(bg, []string{"-config", host, "-check"}, &strings.Builder{}, d); err != nil {
		t.Fatalf("no services: %v", err)
	}
}

// With a min and advertise: admittable, the hub books the min against the
// host and the scale set advertises runners plus what fits (gha-scaleset
// rfc GHA-041); a min the host can't give is refused at start.
func TestRunAdvertisesAdmittable(t *testing.T) {
	bg := context.Background()
	tooBig := writeConfigExtra(t, "", "runner: {resources: {min: {cpus: 4}}}\nhost: {capacity: {cpus: 2}}\n")
	if err := run(bg, []string{"-config", tooBig}, &strings.Builder{}, testDeps(newEngine())); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("min over host: %v", err)
	}
	cfg := writeConfigExtra(t, "", "maxRunners: 10\nrunner: {resources: {min: {cpus: 2}, advertise: admittable}}\nhost: {capacity: {cpus: 8, memoryMB: 100000}}\n")
	pool := &fakePool{}
	d := testDeps(newEngine())
	d.openPool = func(_ context.Context, s ci.PoolSpec) (ci.Pool, error) { pool.spec = s; return pool, nil }
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error)
	go func() { done <- run(ctx, []string{"-config", cfg}, &strings.Builder{}, d) }()
	for range 400 {
		if pool.capacity.Load() != 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if c := pool.capacity.Load(); c != 4 {
		t.Fatalf("8 CPUs / 2-CPU min: 1 runner + 3 fit = 4, got %d", c)
	}
}

// runner.imageAuth pulls runner.image with the credentials (env or file),
// as gha-scaleset does.
func TestImageAuth(t *testing.T) {
	e := newEngine()
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := writeConfigExtra(t, "", "runner: {imageAuth: {username: bot, passwordFile: "+pw+"}}\n")
	if err := run(context.Background(), []string{"-config", cfg, "-check"}, &strings.Builder{}, testDeps(e)); err != nil {
		t.Fatal(err)
	}
	if e.Auth != (engine.ImageAuth{Username: "bot", Password: "s3cret"}) {
		t.Fatalf("auth %+v", e.Auth)
	}
}

// runnerHost finds the IO-limit disk only with a limit set; a lookup error
// fails the start.
func TestRunnerHost(t *testing.T) {
	plain := oneProfile(config.Default())
	d := testDeps(newEngine())
	d.ioDevice = func(string) (string, error) { t.Fatal("looked up without a limit"); return "", nil }
	dns := []string{"10.213.0.1"}
	if rh, err := runnerHost(plain, dns, d); err != nil || rh.IODev != "" || rh.DNS[0] != dns[0] || rh.Slice != "" {
		t.Fatalf("no limit: %+v %v", rh, err)
	}
	c := config.Default()
	c.Run.Resources.Max.IOWriteMBps = 20
	cfg := oneProfile(c)
	var at string
	d.ioDevice = func(p string) (string, error) { at = p; return "8:0", nil }
	if rh, err := runnerHost(cfg, nil, d); err != nil || rh.IODev != "8:0" || at != app.IOLimitsAt {
		t.Fatalf("limit: %+v %v at %q", rh, err, at)
	}
	c.Run.Resources.Max.DiskMB = 2048
	d.env = fakeEnv("STATE_DIRECTORY=/state")
	if rh, err := runnerHost(oneProfile(c), nil, d); err != nil || rh.DiskRoot != "/state/disks" || at != "/state" {
		t.Fatalf("disk cap: limits on the images' disk: %+v %v at %q", rh, err, at)
	}
	d.ioDevice = func(string) (string, error) { return "", errors.New("no sysfs") }
	if _, err := runnerHost(cfg, nil, d); err == nil || !strings.Contains(err.Error(), "runner I/O limits: no sysfs") {
		t.Fatalf("lookup error: %v", err)
	}
	d.ioDevice = nil // the real lookup: either result is fine
	_, _ = runnerHost(cfg, nil, d)
	c = config.Default()
	c.Run.Resources.Min.MemoryMB = 256
	if rh, err := runnerHost(oneProfile(c), nil, d); err != nil || rh.Slice != "gha-runners-default.slice" {
		t.Fatalf("min: slice %q %v", rh.Slice, err)
	}
}

// The root phase stages the start volumes; the main process mounts what
// it staged (checked, never mounted) and refuses to start without it.
func TestRunVolumes(t *testing.T) {
	bg := context.Background()
	shared := t.TempDir()
	cfg := writeConfigExtra(t, "", "volumes: {shared: {hostPath: "+shared+"}}\n")
	d := testDeps(newEngine())
	d.stageDir = filepath.Join(t.TempDir(), "stage")
	d.newNets = func() (netsetup.Networks, error) { return fakeNets{}, nil }
	d.host = fakeHost()
	d.iptables = func(args ...string) (string, error) {
		if args[0] == "-D" || args[0] == "-S" {
			return "", errors.New("absent")
		}
		return "", nil
	}
	root := &stage.Fake{}
	d.stager = func(dir string) stage.Stager {
		if dir != d.stageDir {
			t.Errorf("dir %s", dir)
		}
		return root
	}
	if err := run(bg, []string{"-config", cfg, "-setup-network"}, &strings.Builder{}, d); err != nil || len(root.Calls) != 1 {
		t.Fatalf("root phase: %v %v", root.Calls, err)
	}
	if err := run(bg, []string{"-config", cfg, "-check"}, &strings.Builder{}, d); err == nil || !strings.Contains(err.Error(), "-setup-network") {
		t.Fatalf("unstaged: %v", err)
	}
	e := newEngine()
	d = testDeps(e)
	d.checker = func(string) stage.Stager { return &stage.Fake{} }
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error)
	go func() { done <- run(ctx, []string{"-config", cfg}, &strings.Builder{}, d) }()
	for range 400 {
		if len(e.Runs()) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	runs := e.Runs()
	if len(runs) != 1 || len(runs[0].Mounts) != 1 || runs[0].Mounts[0].Source != "/stage/default-shared" || runs[0].Mounts[0].Target != "/mnt/shared" {
		t.Fatalf("runs %+v", runs)
	}
	cfg = writeConfigExtra(t, "", "volumes: {shared: {hostPath: "+shared+"/gone}}\n")
	err := run(bg, []string{"-config", cfg, "-check"}, &strings.Builder{}, testDeps(newEngine()))
	if err == nil || !strings.Contains(err.Error(), "existing directory") {
		t.Fatalf("missing dir: %v", err)
	}
}

func oneProfile(c *config.Config) *config.Resolved {
	return &config.Resolved{Profiles: []config.Profile{{ID: config.DefaultProfile, Config: c}}}
}

// A max.io* config loads now, and run resolves the disk before the hub.
func TestRunIOLimits(t *testing.T) {
	d := testDeps(newEngine())
	d.ioDevice = func(string) (string, error) { return "", errors.New("gone") }
	cfg := writeConfigExtra(t, "", "runner: {resources: {max: {ioReadIOPS: 100}}}\n")
	if err := run(context.Background(), []string{"-config", cfg, "-check"}, &strings.Builder{}, d); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("lookup error: %v", err)
	}
	e := newEngine()
	d = testDeps(e)
	d.ioDevice = func(string) (string, error) { return "8:0", nil }
	if err := run(context.Background(), []string{"-config", cfg, "-check"}, &strings.Builder{}, d); err != nil {
		t.Fatal(err)
	}
}

// -setup-network also writes the runner slices (not with -check), and a run
// starts runners under the profile's slice.
func TestRootPhaseSlices(t *testing.T) {
	bg := context.Background()
	slices.Dir = t.TempDir()
	var calls []string
	d := testDeps(newEngine())
	d.newNets = func() (netsetup.Networks, error) { return fakeNets{}, nil }
	d.host = fakeHost()
	d.iptables = func(args ...string) (string, error) {
		if args[0] == "-D" || args[0] == "-S" {
			return "", errors.New("absent")
		}
		return "", nil
	}
	d.systemctl = func(a ...string) error { calls = append(calls, strings.Join(a, " ")); return nil }
	cfg := writeConfigExtra(t, "", "limits: {cpus: 4}\n")
	if err := run(bg, []string{"-config", cfg, "-setup-network", "-check"}, &strings.Builder{}, d); err == nil || calls != nil {
		t.Fatalf("check must not write slices (and fails on the empty firewall): %v %v", calls, err)
	}
	if err := run(bg, []string{"-config", cfg, "-setup-network"}, &strings.Builder{}, d); err != nil || len(calls) != 3 || calls[0] != "daemon-reload" {
		t.Fatalf("setup: %v %v", calls, err)
	}
	if _, err := os.Stat(filepath.Join(slices.Dir, "gha-runners-default.slice")); err != nil {
		t.Fatal(err)
	}
	d.systemctl = func(...string) error { return errors.New("no systemd") }
	if err := run(bg, []string{"-config", cfg, "-setup-network"}, &strings.Builder{}, d); err == nil || !strings.Contains(err.Error(), "no systemd") {
		t.Fatalf("systemctl error: %v", err)
	}
	e := newEngine()
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error)
	go func() { done <- run(ctx, []string{"-config", cfg}, &strings.Builder{}, testDeps(e)) }()
	for range 400 {
		if len(e.Runs()) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if runs := e.Runs(); len(runs) != 1 || runs[0].Limits.Parent != "gha-runners-default.slice" {
		t.Fatalf("runs %+v", runs)
	}
}

// fakeHost has the host's DNS at 192.0.2.53, no routes, no addresses.
func fakeHost() netsetup.Host {
	return netsetup.Host{
		DNS:    func(in *netfw.Inputs) { in.ResolvConf = "nameserver 192.0.2.53\n" },
		Routes: func() []string { return nil }, Addrs: func() []string { return nil },
	}
}
