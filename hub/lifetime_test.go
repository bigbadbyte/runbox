package hub

import (
	"context"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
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

// failingSandbox fails Stop and Remove, to check error paths.
type failingSandbox struct{ sandbox.Sandbox }

var errRemove = errors.New("remove failed")

func (failingSandbox) Stop(context.Context, time.Duration) error { return errRemove }
func (failingSandbox) Remove(context.Context) error              { return errRemove }

func TestRemoveErrorsReported(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.StopGrace = time.Millisecond })
	ev, _ := f.hub.Events(bg, "wisp")
	h := f.create("wisp", execJob("a"))
	f.hub.mu.Lock()
	e := f.hub.box["wisp/"+string(h)]
	e.sb = failingSandbox{e.sb}
	f.hub.mu.Unlock()
	if err := f.hub.Drain(bg); !errors.Is(err, errRemove) {
		t.Fatalf("drain: %v", err)
	}
	h = f.create("wisp", execJob("b"))
	f.hub.mu.Lock()
	e = f.hub.box["wisp/"+string(h)]
	e.sb = failingSandbox{e.sb}
	f.hub.mu.Unlock()
	f.clock.Add(2 * time.Hour)
	f.hub.Sweep(bg)
	if e := recv(t, ev); !strings.Contains(e.Detail, "remove failed") {
		t.Fatalf("event detail: %+v", e)
	}
	if err := removeSandbox(bg, failingSandbox{}, 0); !errors.Is(err, errRemove) {
		t.Fatal(err)
	}
}
