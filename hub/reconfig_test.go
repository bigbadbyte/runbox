package hub

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
)

// A replaced profile applies to the next sandbox; running ones keep theirs.
func TestSetProfileAppliesToNext(t *testing.T) {
	f := newFixture(t, nil)
	f.create("wisp", execJob("old"))
	p := f.cfg.Profiles["exec"]
	p.Idle = 3 * time.Minute
	if err := f.hub.SetProfile("exec", p); err != nil {
		t.Fatal(err)
	}
	f.create("wisp", execJob("new"))
	idle := map[string]time.Duration{}
	f.hub.mu.Lock()
	for _, e := range f.hub.box {
		idle[e.res.Name] = e.res.Idle
	}
	f.hub.mu.Unlock()
	if idle["old"] != time.Minute || idle["new"] != 3*time.Minute {
		t.Fatalf("idle: %v", idle)
	}
	if err := f.hub.SetProfile("bad name", Profile{}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("invalid profile: %v", err)
	}
}

// The caller's maps are not the hub's.
func TestNewCopiesConfig(t *testing.T) {
	f := newFixture(t, nil)
	delete(f.cfg.Profiles, "exec")
	delete(f.cfg.Clients, "wisp")
	f.create("wisp", execJob("a"))
	h, err := New(Config{Registry: f.cfg.Registry})
	if err != nil || h.cfg.Profiles == nil || h.cfg.Clients == nil {
		t.Fatalf("empty config: %v", err)
	}
	h.Close()
}

// A client added after Start adopts its sandboxes; one with sandboxes or
// a profile a client uses can't be removed.
func TestClientAddRemove(t *testing.T) {
	f := newFixture(t, nil)
	f.create("ci", agentJob("x"))
	h := f.restart(func(c *Config) { delete(c.Clients, "ci") })
	if rep := h.Start(bg); len(rep.Adopted) != 0 {
		t.Fatalf("no ci yet: %+v", rep)
	}
	if err := h.SetClient("ci", Client{Owner: "wisp", Profiles: []string{"agent"}}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("shared owner: %v", err)
	}
	if err := h.SetClient("ci", Client{Owner: "ci", Profiles: []string{"agent"}}); err != nil {
		t.Fatal(err)
	}
	if rep := h.AdoptClient(bg, "ci"); !slices.Equal(rep.Adopted, []Handle{"agent.x"}) {
		t.Fatalf("adopt ci: %+v", rep)
	}
	if rep := h.AdoptClient(bg, "nobody"); !errors.Is(rep.Errors[0], ErrUnknownClient) {
		t.Fatalf("unknown: %+v", rep)
	}
	if err := h.RemoveProfile("agent"); !errors.Is(err, ErrInUse) {
		t.Fatalf("profile in use: %v", err)
	}
	if err := h.RemoveClient("ci"); !errors.Is(err, ErrInUse) {
		t.Fatalf("client in use: %v", err)
	}
	if err := h.Delete(bg, "ci", "agent.x"); err != nil {
		t.Fatal(err)
	}
	if err := h.RemoveClient("ci"); err != nil {
		t.Fatal(err)
	}
	if err := h.SetClient("wisp", Client{Owner: "wisp", Profiles: []string{"exec"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.RemoveProfile("agent"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Create(bg, "wisp", agentJob("y")); !errors.Is(err, ErrProfileDenied) {
		t.Fatalf("removed profile: %v", err)
	}
}
