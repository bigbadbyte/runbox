package hub

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// restart builds a new hub over fresh backend values sharing the store:
// what a restarted process sees.
func (f *fixture) restart(mutate func(*Config)) *Hub {
	f.t.Helper()
	cfg := baseConfig(f.t, f.store, f.clock)
	if mutate != nil {
		mutate(&cfg)
	}
	f.cfg = cfg
	f.hub.Close()
	f.hub = f.newHub()
	return f.hub
}

// After a restart: running sandboxes are adopted and booked, stopped ones
// and ones no longer placeable are reaped, other owners' are untouched.
func TestStartAdoptsAndReaps(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.Admission = &Ledger{CPUs: 10} })
	f.create("wisp", execJob("live"))
	f.create("wisp", execJob("stopped"))
	f.create("ci", agentJob("agent"))
	strong, _ := f.cfg.Registry.Get("strong")
	sb, _ := strong.Adopt(bg, "wisp/exec.stopped", "wisp")
	_ = sb.Stop(bg, 0)
	// a sandbox of an unknown name and one in a profile the client lost
	weak, _ := f.cfg.Registry.Get("weak")
	if _, err := weak.Create(bg, sandbox.Spec{Owner: "wisp", Name: "stray"}); err != nil {
		t.Fatal(err)
	}
	if _, err := weak.Create(bg, sandbox.Spec{Owner: "wisp", Name: "agent.lost"}); err != nil {
		t.Fatal(err)
	}

	led := &Ledger{CPUs: 10}
	h := f.restart(func(c *Config) {
		c.Admission = led
		cl := c.Clients["wisp"]
		cl.Profiles = []string{"exec"}
		c.Clients["wisp"] = cl
	})
	rep := h.Start(bg)
	if len(rep.Errors) != 0 {
		t.Fatalf("errors: %v", rep.Errors)
	}
	if !slices.Equal(rep.Adopted, []Handle{"agent.agent", "exec.live"}) {
		t.Fatalf("adopted: %v", rep.Adopted)
	}
	reaped := slices.Clone(rep.Reaped)
	slices.Sort(reaped)
	if !slices.Equal(reaped, []string{"wisp/agent.lost", "wisp/exec.stopped", "wisp/stray"}) {
		t.Fatalf("reaped: %v", reaped)
	}
	if got := f.handles("wisp"); !slices.Equal(got, []string{"exec.live"}) {
		t.Fatalf("wisp: %v", got)
	}
	if led.Used().CPUs != 1 {
		t.Fatalf("adopted sandbox not booked: %+v", led.Used())
	}
	if left, _ := weak.List(bg, "wisp"); len(left) != 0 {
		t.Fatalf("reaped sandboxes still exist: %+v", left)
	}
	// the adopted sandbox works and keeps its profile's lifetimes
	if err := f.run("wisp", "exec.live"); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(2 * time.Minute)
	h.Sweep(bg)
	if len(f.handles("wisp")) != 0 {
		t.Fatal("adopted sandbox ignores lifetime.idle")
	}
}

func TestStartReportsErrorsAndSkipsUnavailableBackends(t *testing.T) {
	f := newFixture(t, nil)
	f.create("wisp", execJob("a"))
	h := f.restart(func(c *Config) {
		b, _ := c.Registry.Get("strong")
		b.(*sandboxtest.Backend).PreflightErr = errors.New("gone")
	})
	if rep := h.Start(bg); len(rep.Adopted)+len(rep.Reaped)+len(rep.Errors) != 0 {
		t.Fatalf("unavailable backend touched: %+v", rep)
	}
	strong, weak := newFakes(f.store)
	reg, _ := sandbox.NewRegistry(listFails{strong}, weak)
	h = f.restart(func(c *Config) { c.Registry = reg })
	rep := h.Start(bg)
	if len(rep.Errors) != 2 || !strings.Contains(rep.Errors[0].Error(), "list strong/ci") {
		t.Fatalf("list errors: %v", rep.Errors)
	}
}

// A sandbox that can't be adopted (foreign/not found) is reported, not reaped.
func TestStartAdoptError(t *testing.T) {
	f := newFixture(t, nil)
	f.create("wisp", execJob("a"))
	strong, weak := newFakes(f.store)
	reg, _ := sandbox.NewRegistry(adoptFails{strong}, weak)
	h := f.restart(func(c *Config) { c.Registry = reg })
	rep := h.Start(bg)
	if len(rep.Errors) != 1 || !errors.Is(rep.Errors[0], sandbox.ErrForeign) {
		t.Fatalf("adopt errors: %v", rep.Errors)
	}
}

// The same sandbox found twice (two backends over one store) is adopted
// once; the duplicate is reported and left alone, never removed.
func TestStartDuplicateAdoption(t *testing.T) {
	f := newFixture(t, nil)
	f.create("wisp", execJob("a"))
	h := f.restart(func(c *Config) {
		strong, _ := c.Registry.Get("strong")
		twin := &sandboxtest.Backend{BackendName: "twin", Store: f.store.strong}
		c.Registry, _ = sandbox.NewRegistry(strong, twin)
		c.Profiles["exec"] = Profile{Backends: []string{"strong", "twin"}}
		c.Profiles["agent"] = Profile{Backends: []string{"twin"}}
	})
	rep := h.Start(bg)
	if len(rep.Adopted) != 1 || len(rep.Errors) != 1 || !errors.Is(rep.Errors[0], ErrExists) {
		t.Fatalf("report: %+v", rep)
	}
	if err := f.run("wisp", "exec.a"); err != nil {
		t.Fatalf("adopted sandbox removed by the duplicate: %v", err)
	}
}

// A sandbox another live process holds (a second instance with the same
// owner) is neither adopted nor reaped, even stopped (it may be created but
// not started yet); a stopped one nobody holds is reaped.
func TestStartLeavesHeldSandboxes(t *testing.T) {
	f := newFixture(t, nil)
	f.create("wisp", execJob("theirs"))
	f.create("wisp", execJob("dead"))
	f.create("wisp", execJob("left"))
	f.create("wisp", execJob("gone"))
	strong, _ := f.cfg.Registry.Get("strong")
	sb, _ := strong.Adopt(bg, "wisp/exec.theirs", "wisp")
	sb.(*sandboxtest.Sandbox).SetHeld(true)
	dead, _ := strong.Adopt(bg, "wisp/exec.dead", "wisp")
	_ = dead.Stop(bg, 0)
	dead.(*sandboxtest.Sandbox).SetHeld(true)
	gone, _ := strong.Adopt(bg, "wisp/exec.gone", "wisp")
	_ = gone.Stop(bg, 0)
	rep := f.restart(nil).Start(bg)
	slices.Sort(rep.Held)
	if !slices.Equal(rep.Held, []string{"wisp/exec.dead", "wisp/exec.theirs"}) || !slices.Equal(rep.Adopted, []Handle{"exec.left"}) ||
		!slices.Equal(rep.Reaped, []string{"wisp/exec.gone"}) {
		t.Fatalf("report: %+v", rep)
	}
	if infos, _ := strong.List(bg, "wisp"); len(infos) != 3 {
		t.Fatalf("held sandbox removed: %+v", infos)
	}
}

func TestStartWatchesAdoptedAgent(t *testing.T) {
	f := newFixture(t, nil)
	f.create("ci", agentJob("a"))
	h := f.restart(nil)
	ev, _ := h.Events(bg, "ci")
	h.Start(bg)
	weak, _ := f.cfg.Registry.Get("weak")
	sb, _ := weak.Adopt(bg, "ci/agent.a", "ci")
	_ = sb.Stop(bg, 0)
	if e := recv(t, ev); e.Kind != EventExited {
		t.Fatalf("event: %+v", e)
	}
	h.Close()
	h.watch(&entry{}) // closed hub: no watcher started
}

type listFails struct{ *sandboxtest.Backend }

func (listFails) List(context.Context, string) ([]sandbox.Info, error) {
	return nil, errors.New("boom")
}

type adoptFails struct{ *sandboxtest.Backend }

func (adoptFails) Adopt(_ context.Context, id, _ string) (sandbox.Sandbox, error) {
	return nil, sandbox.ErrForeign
}

// A profile moved to another backend keeps its running sandboxes on the
// old one when it lists it in Adopts; without it they are reaped.
func TestStartAdoptsFromFormerBackend(t *testing.T) {
	f := newFixture(t, nil)
	f.create("ci", agentJob("old"))
	h := f.restart(func(c *Config) {
		p := c.Profiles["agent"]
		p.Backends, p.Adopts = []string{"strong"}, []string{"weak"}
		c.Profiles["agent"] = p
	})
	if rep := h.Start(bg); !slices.Equal(rep.Adopted, []Handle{"agent.old"}) || len(rep.Reaped) != 0 {
		t.Fatalf("with adopts: %+v", rep)
	}
	h = f.restart(func(c *Config) {
		p := c.Profiles["agent"]
		p.Backends = []string{"strong"}
		c.Profiles["agent"] = p
	})
	if rep := h.Start(bg); len(rep.Adopted) != 0 || len(rep.Reaped) != 1 {
		t.Fatalf("without: %+v", rep)
	}
	f.cfg.Profiles["agent"] = Profile{Backends: []string{"weak"}, Adopts: []string{"nope"}}
	if _, err := New(f.cfg); err == nil || !strings.Contains(err.Error(), `backend "nope"`) {
		t.Fatalf("unknown adopts backend: %v", err)
	}
}
