package hub

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// Exec mode: idle counts from the last exec; a running exec is never idle.
func TestIdleLifetimeCountsFromLastExec(t *testing.T) {
	release := make(chan struct{})
	f := newFixture(t, func(c *Config) {
		b, _ := c.Registry.Get("strong")
		b.(*sandboxtest.Backend).Handler = func(_ context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
			if p.Args[0] == "slow" {
				<-release
			}
			return sandbox.ExitStatus{}, nil
		}
	})
	ev, _ := f.hub.Events(bg, "wisp")
	h := f.create("wisp", execJob("a"))
	f.clock.Add(50 * time.Second)
	if err := f.run("wisp", h); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(50 * time.Second) // 100 s since create, 50 s since the exec
	f.hub.Sweep(bg)
	if len(f.handles("wisp")) != 1 {
		t.Fatal("expired although used 50 s ago (idle 1m)")
	}
	p, err := f.hub.Exec(bg, "wisp", h, sandbox.ProcessSpec{Args: []string{"slow"}})
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Add(5 * time.Minute)
	f.hub.Sweep(bg)
	if len(f.handles("wisp")) != 1 {
		t.Fatal("expired while an exec was running")
	}
	close(release)
	if _, err := p.Wait(bg); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(61 * time.Second)
	f.hub.Sweep(bg)
	if len(f.handles("wisp")) != 0 {
		t.Fatal("not expired after idle")
	}
	if e := recv(t, ev); e.Kind != EventIdleExpired || e.Handle != h || e.Detail != "lifetime.idle 1m0s" {
		t.Fatalf("event: %+v", e)
	}
}

// Max counts from creation, however busy the sandbox is.
func TestMaxLifetime(t *testing.T) {
	f := newFixture(t, nil)
	ev, _ := f.hub.Events(bg, "wisp")
	h := f.create("wisp", execJob("a"))
	for range 4 {
		f.clock.Add(15 * time.Minute)
		_ = f.run("wisp", h)
		f.hub.Sweep(bg)
	}
	if len(f.handles("wisp")) != 0 {
		t.Fatal("not expired after max")
	}
	if e := recv(t, ev); e.Kind != EventMaxExpired {
		t.Fatalf("event: %+v", e)
	}
	if f.hub.adm.(*Ledger).Used() != (Capacity{}) {
		t.Fatal("booking not released")
	}
}

func TestSweepLoopRuns(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.SweepEvery = 5 * time.Millisecond })
	ev, _ := f.hub.Events(bg, "wisp")
	f.create("wisp", execJob("a"))
	f.clock.Add(2 * time.Hour)
	f.hub.Start(bg)
	f.hub.Run() // no second sweeper
	if e := recv(t, ev); e.Kind != EventMaxExpired {
		t.Fatalf("event: %+v", e)
	}
}

func TestExecErrors(t *testing.T) {
	f := newFixture(t, nil)
	a := f.create("wisp", agentJob("a"))
	if _, err := f.hub.Exec(bg, "wisp", a, sandbox.ProcessSpec{Args: []string{"x"}}); !errors.Is(err, ErrWrongMode) {
		t.Fatalf("exec in agent mode: %v", err)
	}
	h := f.create("wisp", execJob("e"))
	if _, err := f.hub.Exec(bg, "wisp", h, sandbox.ProcessSpec{}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("empty argv: %v", err)
	}
	p, err := f.hub.Exec(bg, "wisp", h, sandbox.ProcessSpec{Args: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Signal(syscall.SIGTERM); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("signal passes through: %v", err)
	}
	_, _ = p.Wait(bg)
	_, _ = p.Wait(bg) // second Wait must not decrement twice
	f.hub.mu.Lock()
	active := f.hub.box["wisp/"+string(h)].active
	f.hub.mu.Unlock()
	if active != 0 {
		t.Fatalf("active = %d", active)
	}
}

// Agent mode: when the init exits the hub removes the sandbox and says so.
func TestAgentExitRemovesSandbox(t *testing.T) {
	f := newFixture(t, nil)
	ev, _ := f.hub.Events(bg, "ci")
	h := f.create("ci", agentJob("a"))
	weak, _ := f.cfg.Registry.Get("weak")
	sb, err := weak.Adopt(bg, "ci/agent.a", "ci")
	if err != nil {
		t.Fatal(err)
	}
	_ = sb.Stop(bg, 0) // the agent finished
	e := recv(t, ev)
	if e.Kind != EventExited || e.Handle != h || e.Detail != "exit code 0" {
		t.Fatalf("event: %+v", e)
	}
	if len(f.handles("ci")) != 0 {
		t.Fatal("exited sandbox still listed")
	}
}

func TestUpdateLive(t *testing.T) {
	f := newFixture(t, nil)
	h := f.create("wisp", execJob("a"))
	live := Job{APIVersion: APIVersion, Kind: KindJob,
		Live: LivePart{Metrics: Metrics{Labels: map[string]string{"team": "a"}}, Volumes: []VolumeRef{{Kind: "repo"}}},
		Job:  JobPart{ID: "42", Repository: "o/r"}}
	if err := f.hub.UpdateLive(bg, "wisp", h, live); err != nil {
		t.Fatal(err)
	}
	infos, _ := f.hub.List(bg, "wisp")
	if r := infos[0].Resolved; r.Labels["team"] != "a" || r.Job.ID != "42" || len(r.Volumes) != 1 {
		t.Fatalf("live part not applied: %+v", r)
	}
	live.Live.Metrics.Labels = map[string]string{"cost": "x"}
	wantViolations(t, f.hub.UpdateLive(bg, "wisp", h, live), `key "cost" not allowed`)
}

// Start-time fields can't change on a running sandbox: every one is listed.
func TestUpdateLiveRejectsStartFields(t *testing.T) {
	f := newFixture(t, nil)
	h := f.create("wisp", execJob("a"))
	prio := 1
	j := Job{Mode: ModeExec, Profile: "exec", Name: "b", Pool: "p", Agent: Agent{Mount: "/x"},
		Start: StartPart{Priority: &prio}}
	wantViolations(t, f.hub.UpdateLive(bg, "wisp", h, j), "mode:", "profile:", "name:", "pool:", "agent:", "start:")
	j = Job{Start: StartPart{Resources: &Resources{}}}
	wantViolations(t, f.hub.UpdateLive(bg, "wisp", h, j), "start: start-time field")
}

func TestProfilesShowQuotaUseAndAvailability(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		b, _ := c.Registry.Get("strong")
		b.(*sandboxtest.Backend).PreflightErr = errors.New("no runc")
		cl := c.Clients["wisp"]
		cl.MaxSandboxes = 5
		c.Clients["wisp"] = cl
	})
	f.create("wisp", agentJob("a"))
	f.create("ci", agentJob("b"))
	infos, err := f.hub.Profiles(bg, "wisp")
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 || infos[0].Name != "exec" || infos[1].Name != "agent" {
		t.Fatalf("profiles: %+v", infos)
	}
	checkProfileInfos(t, infos[0], infos[1])
	if _, err := f.hub.Profiles(bg, "nobody"); !errors.Is(err, ErrUnknownClient) {
		t.Fatalf("unknown client: %v", err)
	}
}

func checkProfileInfos(t *testing.T, ex, ag ProfileInfo) {
	t.Helper()
	if ex.Available || !strings.Contains(ex.Reason, "isolation_unavailable") || ex.Mode != ModeExec {
		t.Fatalf("exec profile: %+v", ex)
	}
	if !slices.Equal(ex.Overridable, []string{keyIdle, keyLabels, keyCPUs, keyMemoryMB, keyVolumes}) {
		t.Fatalf("overridable: %v", ex.Overridable)
	}
	if !ag.Available || ag.Used != 2 || ag.ClientUsed != 1 || ag.ClientMax != 5 {
		t.Fatalf("agent profile: %+v", ag)
	}
}

func TestEventsEndWithContextAndClose(t *testing.T) {
	f := newFixture(t, nil)
	ctx, cancel := context.WithCancel(bg)
	ch, err := f.hub.Events(ctx, "wisp")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	waitClosed(t, ch)
	ch2, _ := f.hub.Events(bg, "wisp")
	f.hub.Close()
	waitClosed(t, ch2)
	f.hub.Close() // idempotent
	if _, err := f.hub.Events(bg, "wisp"); !errors.Is(err, ErrClosed) {
		t.Fatalf("events after close: %v", err)
	}
	if _, _, err := f.hub.Create(bg, "wisp", execJob("a")); !errors.Is(err, ErrClosed) {
		t.Fatalf("create after close: %v", err)
	}
	if _, err := f.hub.Events(bg, "nobody"); !errors.Is(err, ErrUnknownClient) {
		t.Fatalf("unknown client: %v", err)
	}
}

func waitClosed(t *testing.T, ch <-chan Event) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("unexpected event")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("channel not closed")
	}
}

func TestDrainRemovesEverything(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.StopGrace = time.Millisecond })
	f.create("wisp", execJob("a"))
	f.create("ci", agentJob("b"))
	if err := f.hub.Drain(bg); err != nil {
		t.Fatal(err)
	}
	if len(f.handles("wisp"))+len(f.handles("ci")) != 0 {
		t.Fatal("drain left sandboxes")
	}
	strong, _ := f.cfg.Registry.Get("strong")
	if infos, _ := strong.List(bg, "wisp"); len(infos) != 0 {
		t.Fatalf("backend still has %+v", infos)
	}
}

// failingSandbox fails Stop and Remove while fail is set.
type failingSandbox struct {
	sandbox.Sandbox
	fail *atomic.Bool
}

var errRemove = errors.New("remove failed")

func (f failingSandbox) Stop(ctx context.Context, d time.Duration) error {
	if f.fail.Load() {
		return errRemove
	}
	return f.Sandbox.Stop(ctx, d)
}

func (f failingSandbox) Remove(ctx context.Context) error {
	if f.fail.Load() {
		return errRemove
	}
	return f.Sandbox.Remove(ctx)
}

// breakRemoval makes h's removals fail until the returned flag is cleared.
func (f *fixture) breakRemoval(client string, h Handle) *atomic.Bool {
	fail := &atomic.Bool{}
	fail.Store(true)
	f.hub.mu.Lock()
	e := f.hub.box[client+"/"+string(h)]
	e.sb = failingSandbox{e.sb, fail}
	f.hub.mu.Unlock()
	return fail
}

func (f *fixture) state(client string, h Handle) State {
	f.t.Helper()
	infos, _ := f.hub.List(bg, client)
	for _, i := range infos {
		if i.Handle == h {
			return i.State
		}
	}
	return ""
}

// A failed removal keeps the sandbox (removing, still booked), tells the
// client, and is retried with backoff by Sweep; Delete retries at once.
func TestFailedRemovalIsKeptAndRetried(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.StopGrace = time.Millisecond
		c.Clients["wisp"] = Client{Owner: "wisp", Profiles: []string{"exec", "agent"}, MaxSandboxes: 1}
	})
	ev, _ := f.hub.Events(bg, "wisp")
	h := f.create("wisp", execJob("a"))
	fail := f.breakRemoval("wisp", h)
	f.clock.Add(2 * time.Hour)
	f.hub.Sweep(bg)
	if e := recv(t, ev); e.Kind != EventRemoveFailed || e.Detail != "max-expired: lifetime.max 1h0m0s; remove failed: remove failed" {
		t.Fatalf("event: %+v", e)
	}
	if st := f.state("wisp", h); st != StateRemoving {
		t.Fatalf("state %q", st)
	}
	if _, _, err := f.hub.Create(bg, "wisp", execJob("b")); !errors.Is(err, ErrAdmission) {
		t.Fatalf("slot freed by a failed removal: %v", err)
	}
	if err := f.run("wisp", h); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("exec on a removing sandbox: %v", err)
	}
	f.clock.Add(DefaultRemoveRetry - time.Second)
	f.hub.Sweep(bg) // backoff not over: no attempt
	f.clock.Add(time.Second)
	f.hub.Sweep(bg)
	if e := recv(t, ev); e.Kind != EventRemoveFailed {
		t.Fatalf("retry event: %+v", e)
	}
	if err := f.hub.Delete(bg, "wisp", h); !errors.Is(err, errRemove) {
		t.Fatalf("delete: %v", err)
	}
	recv(t, ev)
	fail.Store(false)
	f.clock.Add(time.Minute)
	f.hub.Sweep(bg)
	if e := recv(t, ev); e.Kind != EventMaxExpired || e.Detail != "lifetime.max 1h0m0s" {
		t.Fatalf("final event: %+v", e)
	}
	if len(f.handles("wisp")) != 0 {
		t.Fatal("still listed")
	}
	f.create("wisp", execJob("b"))
}

func TestRemoveErrorsReported(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.StopGrace = time.Millisecond })
	ev, _ := f.hub.Events(bg, "wisp")
	h := f.create("wisp", execJob("a"))
	fail := f.breakRemoval("wisp", h)
	if err := f.hub.Drain(bg); !errors.Is(err, errRemove) {
		t.Fatalf("drain: %v", err)
	}
	if e := recv(t, ev); e.Kind != EventRemoveFailed || e.Detail != "remove failed: remove failed" {
		t.Fatalf("event: %+v", e)
	}
	fail.Store(false)
	if err := f.hub.Drain(bg); err != nil {
		t.Fatalf("drain retry: %v", err)
	}
	fail.Store(true)
	if err := removeSandbox(bg, failingSandbox{nil, fail}, 0); !errors.Is(err, errRemove) {
		t.Fatal(err)
	}
}

// A removal already in flight is not started twice.
func TestRemovalInFlight(t *testing.T) {
	f := newFixture(t, nil)
	h := f.create("wisp", execJob("a"))
	f.hub.mu.Lock()
	e := f.hub.box["wisp/"+string(h)]
	e.inFlight = true
	f.hub.mu.Unlock()
	if err := f.hub.Delete(bg, "wisp", h); !errors.Is(err, ErrRemoving) {
		t.Fatalf("delete: %v", err)
	}
	f.hub.mu.Lock()
	e.inFlight = false
	f.hub.mu.Unlock()
	if err := f.hub.Delete(bg, "wisp", h); err != nil {
		t.Fatal(err)
	}
}

// ReadFile reads from an agent-mode sandbox without counting as use;
// unknown handles, other clients and file-less backends are refused.
func TestReadFile(t *testing.T) {
	f := newFixture(t, nil)
	h := f.create("ci", agentJob("a"))
	sb := f.store.weak.Sandbox("ci/agent.a")
	sb.SetFile("/run/gha-phases", []byte("runner_start 1\n"))
	if got, err := f.hub.ReadFile(bg, "ci", h, "/run/gha-phases"); err != nil || string(got) != "runner_start 1\n" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := f.hub.ReadFile(bg, "ci", h, "/nope"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := f.hub.ReadFile(bg, "wisp", h, "/run/gha-phases"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("other client: %v", err)
	}
	if f.store.weak.Sandbox("ci/none") != nil {
		t.Fatal("store lookup of an unknown sandbox")
	}
	if err := sb.Remove(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.ReadFile(bg, "/run/gha-phases"); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("removed: %v", err)
	}
	g := newFixture(t, func(c *Config) {
		reg, err := sandbox.NewRegistry(noFilesBackend{&sandboxtest.Backend{BackendName: "weak", Handler: okHandler}})
		if err != nil {
			t.Fatal(err)
		}
		c.Registry = reg
		c.Profiles = map[string]Profile{"agent": {Backends: []string{"weak"}, Mode: ModeAgent}}
		c.Clients = map[string]Client{"ci": {Owner: "ci", Profiles: []string{"agent"}}}
	})
	h = g.create("ci", agentJob("b"))
	if _, err := g.hub.ReadFile(bg, "ci", h, "/run/gha-phases"); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("no reader: %v", err)
	}
}

// InitPid asks the client's own running sandbox; others and pid-less
// backends are refused.
func TestInitPid(t *testing.T) {
	f := newFixture(t, nil)
	h := f.create("ci", agentJob("p"))
	if pid, err := f.hub.InitPid(bg, "ci", h); err != nil || pid != sandboxtest.FakePid {
		t.Fatalf("%d %v", pid, err)
	}
	if _, err := f.hub.InitPid(bg, "wisp", h); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("other client: %v", err)
	}
	g := newFixture(t, func(c *Config) {
		reg, err := sandbox.NewRegistry(noFilesBackend{&sandboxtest.Backend{BackendName: "weak", Handler: okHandler}})
		if err != nil {
			t.Fatal(err)
		}
		c.Registry = reg
		c.Profiles = map[string]Profile{"agent": {Backends: []string{"weak"}, Mode: ModeAgent}}
		c.Clients = map[string]Client{"ci": {Owner: "ci", Profiles: []string{"agent"}}}
	})
	h = g.create("ci", agentJob("q"))
	if _, err := g.hub.InitPid(bg, "ci", h); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("no pids: %v", err)
	}
}

// noFilesBackend makes sandboxes without ReadFile or InitPid.
type noFilesBackend struct{ *sandboxtest.Backend }

func (b noFilesBackend) Create(ctx context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	sb, err := b.Backend.Create(ctx, s)
	return struct{ sandbox.Sandbox }{sb}, err
}

// A profile's StopGrace replaces the hub's.
func TestProfileStopGrace(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.StopGrace = time.Second
		p := c.Profiles["exec"]
		p.StopGrace = time.Millisecond
		c.Profiles["exec"] = p
	})
	if g := f.hub.stopGrace("exec"); g != time.Millisecond {
		t.Fatalf("exec grace %v", g)
	}
	if g := f.hub.stopGrace("agent"); g != time.Second {
		t.Fatalf("hub grace %v", g)
	}
}
