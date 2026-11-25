package hub

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// okHandler finishes every process at once with exit 0.
func okHandler(context.Context, sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
	return sandbox.ExitStatus{}, nil
}

// stores are the fake backends' "daemon state"; they outlive a restart.
type stores struct{ strong, weak *sandboxtest.Store }

// fixture is a hub over two fake backends, "strong" (hardened) and "weak".
type fixture struct {
	t     *testing.T
	clock *clock
	store stores
	cfg   Config
	hub   *Hub
}

const (
	propsHard = "hardened"
)

func newFakes(st stores) (*sandboxtest.Backend, *sandboxtest.Backend) {
	hard, _ := sandbox.Preset(propsHard)
	strong := &sandboxtest.Backend{BackendName: "strong", Props: hard, Handler: okHandler, Store: st.strong}
	weak := &sandboxtest.Backend{BackendName: "weak", Props: sandbox.NewSet(sandbox.PropUserNS), Handler: okHandler, Store: st.weak}
	return strong, weak
}

// baseConfig: client "wisp" (owner wisp) may use "exec" and "agent";
// client "ci" (owner ci) may use "agent".
func baseConfig(t *testing.T, store stores, c *clock) Config {
	t.Helper()
	strong, weak := newFakes(store)
	reg, err := sandbox.NewRegistry(strong, weak)
	if err != nil {
		t.Fatal(err)
	}
	hard, _ := sandbox.Preset(propsHard)
	return Config{
		Registry: reg,
		Now:      c.Now,
		Profiles: map[string]Profile{
			"exec": {
				Require: hard, Backends: []string{"strong", "weak"}, Mode: ModeExec,
				Resources: Resources{CPUs: 1, MemoryMB: 512}, Idle: time.Minute, Max: time.Hour,
				Overridable: Overrides{Fields: map[string]Bound{
					keyCPUs: {Max: "4"}, keyMemoryMB: {Max: "2048"}, keyIdle: {Max: "10m"},
					keyLabels: {Allow: []string{"team"}}, keyVolumes: {Allow: []string{"repo"}},
				}},
			},
			"agent": {Backends: []string{"weak"}, Mode: ModeAgent, Max: time.Hour},
		},
		Clients: map[string]Client{
			"wisp": {Owner: "wisp", Profiles: []string{"exec", "agent"}},
			"ci":   {Owner: "ci", Profiles: []string{"agent"}},
		},
	}
}

func newFixture(t *testing.T, mutate func(*Config)) *fixture {
	t.Helper()
	f := &fixture{t: t, clock: newClock(), store: stores{&sandboxtest.Store{}, &sandboxtest.Store{}}}
	f.cfg = baseConfig(t, f.store, f.clock)
	if mutate != nil {
		mutate(&f.cfg)
	}
	f.hub = f.newHub()
	return f
}

func (f *fixture) newHub() *Hub {
	f.t.Helper()
	h, err := New(f.cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(h.Close)
	return h
}

func execJob(name string) Job {
	return Job{APIVersion: APIVersion, Kind: KindJob, Profile: "exec", Name: name}
}

func agentJob(name string) Job {
	return Job{APIVersion: APIVersion, Kind: KindJob, Mode: ModeAgent, Profile: "agent", Name: name, Agent: Agent{Contract: "github/v1"}}
}

func (f *fixture) create(client string, j Job) Handle {
	f.t.Helper()
	h, _, err := f.hub.Create(context.Background(), client, j)
	if err != nil {
		f.t.Fatalf("create %s: %v", j.Name, err)
	}
	return h
}

func (f *fixture) handles(client string) []string {
	f.t.Helper()
	infos, err := f.hub.List(context.Background(), client)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, i := range infos {
		out = append(out, string(i.Handle))
	}
	return out
}

func (f *fixture) run(client string, h Handle) error {
	f.t.Helper()
	p, err := f.hub.Exec(context.Background(), client, h, sandbox.ProcessSpec{Args: []string{"true"}})
	if err != nil {
		return err
	}
	_, err = p.Wait(context.Background())
	return err
}

func wantViolations(t *testing.T, err error, parts ...string) {
	t.Helper()
	var ij *InvalidJobError
	if !errors.As(err, &ij) || !errors.Is(err, ErrInvalidJob) {
		t.Fatalf("want *InvalidJobError, got %v", err)
	}
	if len(ij.Violations) != len(parts) {
		t.Fatalf("want %d violations, got %d: %q", len(parts), len(ij.Violations), ij.Violations)
	}
	for i, p := range parts {
		if !strings.Contains(ij.Violations[i], p) {
			t.Errorf("violation %d = %q, want it to contain %q", i, ij.Violations[i], p)
		}
	}
}

func recv(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return Event{}
}
