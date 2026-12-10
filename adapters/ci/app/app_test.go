package app

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/scaler"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

var bg = context.Background()

type pool struct{}

func (pool) Accept(context.Context, []string) error { return nil }
func (pool) Register(_ context.Context, n string) (ci.Registration, error) {
	return ci.Registration{ID: n, Env: map[string]string{"ACTIONS_RUNNER_INPUT_JITCONFIG": "jit"}}, nil
}
func (pool) Revoke(context.Context, string) error { return nil }

var testDNS = []string{"10.0.0.1", "10.0.0.2"}

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte("url: https://github.com/acme\nname: acme\ntoken: t\nmaxRunners: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newHub(t *testing.T, c *config.Config) (*hub.Hub, *[]sandbox.Spec) {
	t.Helper()
	b := &sandboxtest.Backend{BackendName: "sysbox"}
	reg, err := sandbox.NewRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	cfg := hubCfg(c, reg, Runtimes[0], RunnerHost{DNS: testDNS})
	var specs []sandbox.Spec
	p := cfg.Profiles[Profile]
	inner := p.Prepare
	p.Prepare = func(ctx context.Context, r hub.Resolved, s *sandbox.Spec) error {
		err := inner(ctx, r, s)
		specs = append(specs, *s)
		return err
	}
	cfg.Profiles[Profile] = p
	h, err := hub.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h, &specs
}

// The runner spec carries the image, its entrypoint, the network, DNS for
// the container and its nested dockerd, the limits and the JIT env.
func TestHubConfigRunnerSpec(t *testing.T) {
	c := testConfig(t)
	h, specs := newHub(t, c)
	sc, err := scaler.New(ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil), pool{}, h)
	if err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	if err := sc.HandleEvent(bg, ci.Event{Demand: 5}); err != nil {
		t.Fatal(err)
	}
	if len(*specs) != 2 {
		t.Fatalf("maxRunners: %d specs", len(*specs))
	}
	s := (*specs)[0]
	if s.Owner != Owner || s.Image != config.DefaultRunnerImage || s.Network != "gha-ci" || !slices.Equal(s.Init, RunnerInit) {
		t.Fatalf("spec %+v", s)
	}
	if !slices.Equal(s.DNS, testDNS) || !slices.Contains(s.Env, "GHA_RUNNER_DNS=10.0.0.1,10.0.0.2") ||
		!slices.Contains(s.Env, "ACTIONS_RUNNER_INPUT_JITCONFIG=jit") {
		t.Fatalf("dns/env %+v", s)
	}
	if s.Limits != (sandbox.Limits{CPUMillis: 4000, MemoryBytes: 10240 << 20, Pids: 16384}) {
		t.Fatalf("limits %+v", s.Limits)
	}
	p := hubCfg(c, nil, Runtimes[0], RunnerHost{}).Profiles[Profile]
	var bare sandbox.Spec
	_ = p.Prepare(bg, hub.Resolved{}, &bare)
	if len(bare.Env) != 0 {
		t.Fatalf("no DNS, no env: %v", bare.Env)
	}
}

// A driver's own init (ci.ImageContract.Init) replaces RunnerInit.
func TestHubConfigDriverInit(t *testing.T) {
	own := []string{"/bin/own-init", "-x"}
	p := hubCfg(testConfig(t), nil, Runtimes[0], RunnerHost{Init: own}).Profiles[Profile]
	var s sandbox.Spec
	if _ = p.Prepare(bg, hub.Resolved{}, &s); !slices.Equal(s.Init, own) {
		t.Fatalf("driver init: %v", s.Init)
	}
}

// session fails its first run, then blocks until ctx ends.
type session struct {
	mu   sync.Mutex
	runs int
}

func (s *session) Run(ctx context.Context, h ci.Handler) error {
	s.mu.Lock()
	s.runs++
	n := s.runs
	s.mu.Unlock()
	if n == 1 {
		return errors.New("session conflict")
	}
	if err := h.HandleEvent(ctx, ci.Event{Demand: 1}); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func (s *session) count() int { s.mu.Lock(); defer s.mu.Unlock(); return s.runs }

func TestRunReconnectsAndShutsDown(t *testing.T) {
	TickEvery, FirstBackoff, MaxBackoff = 5*time.Millisecond, time.Millisecond, 2*time.Millisecond
	c := testConfig(t)
	h, _ := newHub(t, c)
	h.Start(bg)
	o := ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil)
	o.AssignGrace = time.Nanosecond
	sc, _ := scaler.New(o, pool{}, h)
	ctx, cancel := context.WithCancel(bg)
	sess := &session{}
	done := make(chan error)
	mon := &monitor{}
	go func() { done <- Run(ctx, sess, sc, slog.New(slog.DiscardHandler), mon) }()
	for range 400 {
		if len(sc.Runners()) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if sess.count() != 2 || len(sc.Runners()) != 1 {
		t.Fatalf("runs %d runners %v", sess.count(), sc.Runners())
	}
	time.Sleep(20 * time.Millisecond) // a few ticks
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(sc.Runners()) != 0 {
		t.Fatal("idle runner left after shutdown")
	}
	mon.mu.Lock()
	defer mon.mu.Unlock()
	if !mon.ready || mon.observed < 3 || mon.restarts < 1 || mon.last.Online || mon.last.Idle != 0 || mon.last.Max != c.MaxRunners {
		t.Fatalf("monitor %+v", mon)
	}
}

// monitor records Monitor calls.
type monitor struct {
	mu       sync.Mutex
	ready    bool
	observed int
	restarts int
	last     scaler.Stats
}

func (m *monitor) Restarted() { m.mu.Lock(); m.restarts++; m.mu.Unlock() }

func (m *monitor) SetReady() { m.mu.Lock(); m.ready = true; m.mu.Unlock() }
func (m *monitor) Observe(st scaler.Stats) {
	m.mu.Lock()
	m.observed++
	m.last = st
	m.mu.Unlock()
}

// listFails makes the hub's List fail (adoption), or Events (watch).
type listFails struct {
	*hub.Hub
	events bool
}

func (l listFails) List(context.Context, string) ([]hub.SandboxInfo, error) {
	return nil, errors.New("list")
}
func (l listFails) Events(ctx context.Context, c string) (<-chan hub.Event, error) {
	if l.events {
		return nil, errors.New("events")
	}
	return l.Hub.Events(ctx, c)
}

func TestRunStartErrors(t *testing.T) {
	c := testConfig(t)
	h, _ := newHub(t, c)
	for _, lf := range []listFails{{h, false}, {h, true}} {
		sc, _ := scaler.New(ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil), pool{}, lf)
		if err := Run(bg, &session{}, sc, slog.New(slog.DiscardHandler), nil); err == nil {
			t.Fatal("want error")
		}
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	sc, _ := scaler.New(ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil), pool{}, h)
	FirstBackoff = time.Hour
	if err := Run(ctx, &session{}, sc, slog.New(slog.DiscardHandler), nil); err != nil {
		t.Fatalf("cancelled during backoff: %v", err)
	}
}

// The job store lives in stateDir under gha-scaleset's file name.
func TestScalerOptionsJobStore(t *testing.T) {
	c := testConfig(t)
	if ScalerOptions(config.DefaultProfile, c, "github/v1", t.TempDir(), nil).Jobs == nil {
		t.Fatal("no job store")
	}
	if ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil).Jobs != nil {
		t.Fatal("store without a dir")
	}
}

// runner.timeouts.start reaches the scaler, which reads phases via the hub.
func TestScalerOptionsStartTimeout(t *testing.T) {
	c := testConfig(t)
	c.Run.Timeouts.Start.Duration = 5 * time.Minute
	c.Run.Timeouts.Admission.Duration = 10 * time.Minute
	if o := ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil); o.StartTimeout != 5*time.Minute || o.AdmissionTimeout != 10*time.Minute {
		t.Fatalf("start timeout %v admission %v", o.StartTimeout, o.AdmissionTimeout)
	}
}

// hubCfg is HubConfig for one root profile.
func hubCfg(c *config.Config, reg *sandbox.Registry, rt Runtime, rh RunnerHost) hub.Config {
	return HubConfig(reg, []ProfileHost{{Profile: config.Profile{ID: config.DefaultProfile, Config: c}, Runtime: rt, Host: rh}})
}
