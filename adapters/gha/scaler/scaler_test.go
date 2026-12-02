package scaler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

var bg = context.Background()

// fakePool records the CI calls.
type fakePool struct {
	mu          sync.Mutex
	accepted    []string
	registered  []string
	revoked     []string
	acceptErr   error
	registerErr error
	revokeErr   error
}

func (p *fakePool) Accept(_ context.Context, refs []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accepted = append(p.accepted, refs...)
	return p.acceptErr
}

func (p *fakePool) Register(_ context.Context, name string) (ci.Registration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.registerErr != nil {
		return ci.Registration{}, p.registerErr
	}
	p.registered = append(p.registered, name)
	return ci.Registration{ID: "id-" + name, Env: map[string]string{"ACTIONS_RUNNER_INPUT_JITCONFIG": "jit-" + name}}, nil
}

func (p *fakePool) Revoke(_ context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.revoked = append(p.revoked, id)
	return p.revokeErr
}

func (p *fakePool) revokes() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.revoked...)
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type fixture struct {
	t       *testing.T
	backend *sandboxtest.Backend
	store   *sandboxtest.Store
	hub     *hub.Hub
	pool    *fakePool
	clock   *clock
	sc      *Scaler
	opts    Options
}

func newFixture(t *testing.T, mutate func(*Options, *hub.Config)) *fixture {
	t.Helper()
	f := &fixture{t: t, store: &sandboxtest.Store{}, pool: &fakePool{}, clock: &clock{t: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}}
	f.opts = Options{Client: "gha", Profile: "gha", NamePrefix: "gha-acme-", Contract: "github/v1", MaxRunners: 3, Now: f.clock.Now}
	cfg := f.hubConfig()
	if mutate != nil {
		mutate(&f.opts, &cfg)
	}
	f.startHub(cfg)
	f.sc = f.newScaler()
	return f
}

func (f *fixture) hubConfig() hub.Config {
	f.backend = &sandboxtest.Backend{BackendName: "fake", Props: sandbox.NewSet(sandbox.PropUserNS), Store: f.store}
	reg, err := sandbox.NewRegistry(f.backend)
	if err != nil {
		f.t.Fatal(err)
	}
	return hub.Config{
		Registry: reg, Now: f.clock.Now,
		Profiles: map[string]hub.Profile{"gha": {Backends: []string{"fake"}, Mode: hub.ModeAgent, Image: "runner:1"}},
		Clients:  map[string]hub.Client{"gha": {Owner: "gha", Profiles: []string{"gha"}}},
	}
}

func (f *fixture) startHub(cfg hub.Config) {
	h, err := hub.New(cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(h.Close)
	h.Start(bg)
	f.hub = h
}

func (f *fixture) newScaler() *Scaler {
	sc, err := New(f.opts, f.pool, f.hub)
	if err != nil {
		f.t.Fatal(err)
	}
	return sc
}

func (f *fixture) event(ev ci.Event) {
	f.t.Helper()
	if err := f.sc.HandleEvent(bg, ev); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) names() []string {
	var out []string
	for n := range f.sc.Runners() {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func (f *fixture) hubCount() int {
	infos, err := f.hub.List(bg, "gha")
	if err != nil {
		f.t.Fatal(err)
	}
	return len(infos)
}

// exit makes a runner's init exit, as the runner does after its one job.
func (f *fixture) exit(name string) {
	f.t.Helper()
	sb, err := f.backend.Adopt(bg, "gha/gha."+name, "gha")
	if err != nil {
		f.t.Fatal(err)
	}
	if err := sb.Stop(bg, 0); err != nil {
		f.t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 400 {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestOptionsValidate(t *testing.T) {
	ok := Options{Client: "c", Profile: "p", NamePrefix: "gha-", Contract: "github/v1", MaxRunners: 1}
	if _, err := New(ok, &fakePool{}, nil); err != nil {
		t.Fatal(err)
	}
	bad := Options{NamePrefix: strings.Repeat("x", MaxPrefixLen+1), MinRunners: 2, MaxRunners: 1}
	_, err := New(bad, nil, nil)
	for _, m := range []string{"required", "name prefix", "min 2 max 1"} {
		if err == nil || !strings.Contains(err.Error(), m) {
			t.Errorf("want %q in %v", m, err)
		}
	}
}

// Demand starts runners up to max; each gets its JIT config as env and an
// agent-mode sandbox of the profile's image.
func TestDemandStartsRunners(t *testing.T) {
	var specs []sandbox.Spec
	f := newFixture(t, func(_ *Options, c *hub.Config) {
		p := c.Profiles["gha"]
		p.Prepare = func(_ context.Context, _ hub.Resolved, s *sandbox.Spec) error { specs = append(specs, *s); return nil }
		c.Profiles["gha"] = p
	})
	f.event(ci.Event{Demand: 5})
	if len(f.names()) != 0 {
		t.Fatal("started while offline")
	}
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 5, Available: []ci.Offer{{Ref: "1"}, {Ref: "2"}}})
	if f.sc.Target() != 3 || len(f.names()) != 3 || f.hubCount() != 3 {
		t.Fatalf("target %d runners %v hub %d", f.sc.Target(), f.names(), f.hubCount())
	}
	if !slices.Equal(f.pool.accepted, []string{"1", "2"}) {
		t.Fatalf("accepted %v", f.pool.accepted)
	}
	s := specs[0]
	name := strings.TrimPrefix(s.Name, "gha.")
	if !strings.HasPrefix(name, "gha-acme-") || len(name) != len("gha-acme-")+nameHexLen {
		t.Fatalf("runner name %q", name)
	}
	if s.Image != "runner:1" || !slices.Contains(s.Env, "ACTIONS_RUNNER_INPUT_JITCONFIG=jit-"+name) {
		t.Fatalf("spec %+v", s)
	}
}

func TestAcceptErrorStopsEvent(t *testing.T) {
	f := newFixture(t, nil)
	f.pool.acceptErr = errors.New("boom")
	f.sc.SetOnline(true)
	if err := f.sc.HandleEvent(bg, ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1"}}}); err == nil {
		t.Fatal("want error")
	}
	if len(f.names()) != 0 {
		t.Fatal("scaled despite the error (the event is redelivered)")
	}
}

// A completed job retires its runner and does not revoke it; a runner
// whose init exits is forgotten via the hub's event.
func TestCompletedAndExited(t *testing.T) {
	f := newFixture(t, nil)
	if err := f.sc.Watch(bg); err != nil {
		t.Fatal(err)
	}
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	n := f.names()
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n[0]}, {Runner: "unknown"}}})
	if !f.sc.Runners()[n[0]] {
		t.Fatal("not busy")
	}
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n[0]}}})
	if got := f.names(); !slices.Equal(got, n[1:]) || f.hubCount() != 1 {
		t.Fatalf("runners %v hub %d", got, f.hubCount())
	}
	if len(f.pool.revokes()) != 0 {
		t.Fatalf("busy runner revoked: %v", f.pool.revokes())
	}
	f.exit(n[1])
	waitFor(t, "exit forgotten", func() bool { return len(f.sc.Runners()) == 0 })
	if !slices.Equal(f.pool.revokes(), []string{"id-" + n[1]}) {
		t.Fatalf("never-busy runner not revoked: %v", f.pool.revokes())
	}
}

func TestIdleTimeoutKeepsMin(t *testing.T) {
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.MinRunners, o.IdleTimeout = 1, 10*time.Minute })
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	n := f.names()
	f.event(ci.Event{Demand: 0, Started: []ci.RunnerJob{{Runner: n[0]}}})
	f.clock.Add(11 * time.Minute)
	f.sc.Tick(bg)
	// Busy n[0] stays; of the two idle runners, one goes (min 1 idle kept).
	if got := f.sc.Runners(); len(got) != 2 || !got[n[0]] {
		t.Fatalf("runners %v", got)
	}
	if len(f.pool.revokes()) != 1 {
		t.Fatalf("revokes %v", f.pool.revokes())
	}
}

func TestStartFailures(t *testing.T) {
	f := newFixture(t, func(_ *Options, c *hub.Config) { c.Admission = &hub.Ledger{CPUs: 1} })
	f.sc.SetOnline(true)
	f.pool.registerErr = errors.New("github down")
	f.event(ci.Event{Demand: 1})
	if len(f.names()) != 0 {
		t.Fatal("started without registration")
	}
	f.pool.registerErr = nil
	f.backend.CreateErr = errors.New("no runtime")
	f.pool.revokeErr = errors.New("also down")
	f.event(ci.Event{Demand: 1})
	if len(f.names()) != 0 || len(f.pool.revokes()) != 1 {
		t.Fatalf("runners %v revokes %v", f.names(), f.pool.revokes())
	}
}

func TestAdmissionRefusalWaits(t *testing.T) {
	f := newFixture(t, func(_ *Options, c *hub.Config) {
		c.Admission = &hub.Ledger{CPUs: 1}
		p := c.Profiles["gha"]
		p.Resources = hub.Resources{CPUs: 1}
		c.Profiles["gha"] = p
	})
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 3})
	if len(f.names()) != 1 {
		t.Fatalf("runners %v", f.names())
	}
	if got := f.pool.revokes(); len(got) != 1 {
		t.Fatalf("refused runner's registration not revoked: %v", got)
	}
}

// After a restart the hub adopts the sandboxes and the scaler adopts the
// runners as busy: never idle-removed, never revoked.
func TestAdoptAfterRestart(t *testing.T) {
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.IdleTimeout = time.Minute })
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	before := f.names()
	f.hub.Close()
	f.startHub(f.hubConfig())
	f.sc = f.newScaler()
	if n, err := f.sc.Adopt(bg); err != nil || n != 2 {
		t.Fatalf("adopted %d: %v", n, err)
	}
	if n, _ := f.sc.Adopt(bg); n != 0 {
		t.Fatal("adopted twice")
	}
	if !slices.Equal(f.names(), before) {
		t.Fatalf("runners %v want %v", f.names(), before)
	}
	f.clock.Add(time.Hour)
	f.sc.Tick(bg)
	f.sc.Shutdown(bg, false)
	if len(f.names()) != 2 || len(f.pool.revokes()) != 0 {
		t.Fatalf("adopted runners touched: %v %v", f.names(), f.pool.revokes())
	}
	f.sc.Shutdown(bg, true)
	if len(f.names()) != 0 || f.hubCount() != 0 || len(f.pool.revokes()) != 0 {
		t.Fatalf("killBusy: %v hub %d revokes %v", f.names(), f.hubCount(), f.pool.revokes())
	}
}

// Shutdown removes idle runners (revoking them) and keeps busy ones.
func TestShutdownKeepsBusy(t *testing.T) {
	f := newFixture(t, nil)
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	n := f.names()
	f.event(ci.Event{Demand: 2, Started: []ci.RunnerJob{{Runner: n[0]}}})
	f.clock.Add(DefaultAssignGrace)
	f.sc.Shutdown(bg, false)
	if !slices.Equal(f.names(), n[:1]) || !slices.Equal(f.pool.revokes(), []string{"id-" + n[1]}) {
		t.Fatalf("runners %v revokes %v", f.names(), f.pool.revokes())
	}
	f.event(ci.Event{Demand: 5})
	if len(f.names()) != 1 {
		t.Fatal("scaled after shutdown")
	}
}

// failingHub wraps the hub to fail Delete/List/Events on demand.
type failingHub struct {
	*hub.Hub
	deleteErr, listErr, eventsErr error
}

func (h *failingHub) Delete(ctx context.Context, c string, hd hub.Handle) error {
	if h.deleteErr != nil {
		return h.deleteErr
	}
	return h.Hub.Delete(ctx, c, hd)
}

func (h *failingHub) List(ctx context.Context, c string) ([]hub.SandboxInfo, error) {
	if h.listErr != nil {
		return nil, h.listErr
	}
	return h.Hub.List(ctx, c)
}

func (h *failingHub) Events(ctx context.Context, c string) (<-chan hub.Event, error) {
	if h.eventsErr != nil {
		return nil, h.eventsErr
	}
	return h.Hub.Events(ctx, c)
}

// A failed removal keeps the runner pending; Tick retries it.
func TestRemovalRetry(t *testing.T) {
	f := newFixture(t, nil)
	fh := &failingHub{Hub: f.hub}
	sc, err := New(f.opts, f.pool, fh)
	if err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	if err := sc.HandleEvent(bg, ci.Event{Demand: 1}); err != nil {
		t.Fatal(err)
	}
	var name string
	for n := range sc.Runners() {
		name = n
	}
	fh.deleteErr = errors.New("daemon busy")
	_ = sc.HandleEvent(bg, ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: name}}})
	if _, ok := sc.Runners()[name]; !ok {
		t.Fatal("dropped despite failed removal")
	}
	fh.deleteErr = nil
	sc.Tick(bg)
	if len(sc.Runners()) != 0 || f.hubCount() != 0 {
		t.Fatalf("not retried: %v", sc.Runners())
	}
}

func TestSyncAndListErrors(t *testing.T) {
	f := newFixture(t, nil)
	fh := &failingHub{Hub: f.hub}
	sc, err := New(f.opts, f.pool, fh)
	if err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	if err := sc.HandleEvent(bg, ci.Event{Demand: 1}); err != nil {
		t.Fatal(err)
	}
	if err := sc.Sync(bg); err != nil || len(sc.Runners()) != 1 {
		t.Fatalf("sync dropped a live runner: %v", err)
	}
	for n := range sc.Runners() {
		if err := f.hub.Delete(bg, "gha", hub.Handle("gha."+n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := sc.Sync(bg); err != nil || len(sc.Runners()) != 0 {
		t.Fatalf("sync kept a gone runner: %v %v", err, sc.Runners())
	}
	fh.listErr, fh.eventsErr = errors.New("list"), errors.New("events")
	if _, err := sc.Adopt(bg); err == nil {
		t.Fatal("Adopt: want error")
	}
	if err := sc.Sync(bg); err == nil {
		t.Fatal("Sync: want error")
	}
	if err := sc.Watch(bg); err == nil {
		t.Fatal("Watch: want error")
	}
}

// An idle runner younger than AssignGrace may have a job in flight, so
// Shutdown leaves it for the next process.
func TestShutdownKeepsYoung(t *testing.T) {
	f := newFixture(t, nil)
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	f.sc.Shutdown(bg, false)
	if len(f.names()) != 1 || f.hubCount() != 1 || len(f.pool.revokes()) != 0 {
		t.Fatalf("young runner removed: %v revokes %v", f.names(), f.pool.revokes())
	}
}

// A job past JobTimeout has its runner removed; an adopted runner (job
// start unknown) is timed out JobTimeout after adoption, as in gha-scaleset.
func TestJobTimeout(t *testing.T) {
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.JobTimeout = 10 * time.Minute })
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	n := f.names()
	f.event(ci.Event{Demand: 0, Started: []ci.RunnerJob{{Runner: n[0]}}})
	f.clock.Add(5 * time.Minute)
	f.event(ci.Event{Demand: 0, Started: []ci.RunnerJob{{Runner: n[0]}}}) // redelivered: busy-since kept
	f.clock.Add(6 * time.Minute)
	f.sc.Tick(bg)
	if len(f.names()) != 0 || f.hubCount() != 0 || len(f.pool.revokes()) != 0 {
		t.Fatalf("job timeout: %v hub %d revokes %v", f.names(), f.hubCount(), f.pool.revokes())
	}
	f.event(ci.Event{Demand: 1})
	f.hub.Close()
	f.startHub(f.hubConfig())
	f.sc = f.newScaler()
	if n, err := f.sc.Adopt(bg); err != nil || n != 1 {
		t.Fatalf("adopt %d %v", n, err)
	}
	f.clock.Add(9 * time.Minute)
	f.sc.Tick(bg)
	if len(f.names()) != 1 {
		t.Fatal("adopted runner timed out early")
	}
	f.clock.Add(2 * time.Minute)
	f.sc.Tick(bg)
	if len(f.names()) != 0 {
		t.Fatal("adopted runner not timed out")
	}
}

// rec counts Recorder calls.
type rec struct {
	mu     sync.Mutex
	counts map[string]int
	durs   []time.Duration
}

func (r *rec) inc(k string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[k]++
}

func (r *rec) get(k string) int { r.mu.Lock(); defer r.mu.Unlock(); return r.counts[k] }

func (r *rec) RunnerStarted()              { r.inc("started") }
func (r *rec) RunnerStartFailed()          { r.inc("startFailed") }
func (r *rec) RunnerRemoved(reason string) { r.inc("removed:" + reason) }
func (r *rec) RunnerRemoveFailed()         { r.inc("removeFailed") }
func (r *rec) JobStarted()                 { r.inc("jobStarted") }
func (r *rec) JobCompleted(res string, d time.Duration) {
	r.inc("job:" + res)
	r.mu.Lock()
	r.durs = append(r.durs, d)
	r.mu.Unlock()
}

// The recorder sees starts, jobs (with their run time) and removals by
// reason; Stats counts idle, busy and pending runners.
func TestRecorderAndStats(t *testing.T) {
	r := &rec{}
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.Recorder = r; o.MinRunners = 1 })
	fh := &failingHub{Hub: f.hub}
	sc, err := New(f.opts, f.pool, fh)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Watch(bg); err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	_ = sc.HandleEvent(bg, ci.Event{Demand: 2})
	var n []string
	for name := range sc.Runners() {
		n = append(n, name)
	}
	slices.Sort(n)
	_ = sc.HandleEvent(bg, ci.Event{Demand: 2, Started: []ci.RunnerJob{{Runner: n[0]}}})
	if st := sc.Stats(); st != (Stats{Desired: 3, Idle: 2, Busy: 1, Min: 1, Max: 3, Online: true}) {
		t.Fatalf("stats %+v", st)
	}
	f.clock.Add(time.Minute)
	_ = sc.HandleEvent(bg, ci.Event{Demand: -1, Completed: []ci.RunnerJob{{Runner: n[0], Result: "success"}, {Runner: "unknown"}}})
	fh.deleteErr = errors.New("busy daemon")
	_ = sc.HandleEvent(bg, ci.Event{Demand: -1, Completed: []ci.RunnerJob{{Runner: n[1]}}})
	if st := sc.Stats(); st.Pending != 1 {
		t.Fatalf("pending %+v", st)
	}
	fh.deleteErr = nil
	f.exit(n[2])
	waitFor(t, "exit recorded", func() bool { return r.get("removed:exited") == 1 })
	if r.get("started") < 3 || r.get("jobStarted") != 1 || r.get("job:success") != 1 || r.get("removed:job_completed") != 1 ||
		r.get("removeFailed") < 1 || r.durs[0] != time.Minute {
		t.Fatalf("counts %v durs %v", r.counts, r.durs)
	}
	f.pool.registerErr = errors.New("down")
	sc.Tick(bg)
	if r.get("startFailed") == 0 {
		t.Fatal("start failure not recorded")
	}
}

func TestHubReason(t *testing.T) {
	for k, want := range map[hub.EventKind]string{hub.EventExited: ReasonExited, hub.EventMaxExpired: ReasonTimeout,
		hub.EventIdleExpired: ReasonTimeout, hub.EventEvicted: ReasonOther} {
		if got := hubReason(k); got != want {
			t.Errorf("%s: %s want %s", k, got, want)
		}
	}
	var n nopRecorder
	n.RunnerStarted()
	n.RunnerStartFailed()
	n.RunnerRemoved("")
	n.RunnerRemoveFailed()
	n.JobStarted()
	n.JobCompleted("", 0)
}

// A failed hub removal is not a gone runner: it keeps its slots until the
// hub reports the removal done.
func TestHubRemoveFailedKeepsRunner(t *testing.T) {
	f := newFixture(t, nil)
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	n := f.names()
	f.sc.handleHubEvent(bg, hub.Event{Kind: hub.EventRemoveFailed, Handle: hub.Handle("gha." + n[0]), Detail: "boom"})
	if got := f.names(); !slices.Equal(got, n) {
		t.Fatalf("runners %v", got)
	}
	f.sc.handleHubEvent(bg, hub.Event{Kind: hub.EventMaxExpired, Handle: hub.Handle("gha." + n[0])})
	if len(f.names()) != 0 {
		t.Fatal("not forgotten")
	}
}

// The pool withdraws its claim for room once it wants no more runners,
// and on shutdown.
func TestWithdraw(t *testing.T) {
	n := 0
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.Withdraw = func() { n++ } })
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	if n == 0 {
		t.Fatal("no withdraw at target")
	}
	n = 0
	f.sc.Shutdown(bg, true)
	if n != 1 {
		t.Fatalf("shutdown withdraws %d", n)
	}
}
