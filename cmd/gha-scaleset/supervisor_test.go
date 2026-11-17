package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/configuration"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/ci"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/testutil"
)

// rfc GHA-029 §3/§4: the supervisor applies reloads to running profiles.

// idlePool: a session that just waits (counts its runs).
type idlePool struct {
	mu   sync.Mutex
	runs int
}

func (p *idlePool) Info() ci.PoolInfo                      { return ci.PoolInfo{} }
func (p *idlePool) Accept(context.Context, []string) error { return nil }
func (p *idlePool) Revoke(context.Context, string) error   { return nil }
func (p *idlePool) Delete(context.Context) error           { return nil }
func (p *idlePool) Register(_ context.Context, n string) (ci.Registration, error) {
	return ci.Registration{ID: n}, nil
}
func (p *idlePool) Run(ctx context.Context, _ ci.Handler) error {
	p.mu.Lock()
	p.runs++
	p.mu.Unlock()
	<-ctx.Done()
	return ctx.Err()
}

func supProfile(id string, max int) config.Profile {
	p := testProfile(id, id)
	p.Config.MaxRunners = max
	p.Config.Run.NamePrefix = "gha-" + id + "-"
	p.Config.Volumes = config.VolumesConfig{}
	return p
}

func newTestSupervisor(t *testing.T) (*supervisor, map[string]*idlePool, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	d := &daemon{log: discard(), res: &config.Resolved{}}
	d.budget = scaler.NewBudget(10)
	pools := map[string]*idlePool{}
	var mu sync.Mutex
	s := newSupervisor(ctx, d)
	s.start = func(_ context.Context, p config.Profile) (readyProfile, error) {
		mu.Lock()
		defer mu.Unlock()
		pool := &idlePool{}
		pools[p.ID] = pool
		return readyProfile{p: p, pool: pool, log: discard(), rt: testutil.NewFake()}, nil
	}
	t.Cleanup(func() { cancel(); _ = s.wait() })
	return s, pools, cancel
}

func waitScaler(t *testing.T, s *supervisor, id string) *scaler.Scaler {
	t.Helper()
	for i := 0; i < 200; i++ {
		s.mu.Lock()
		pr := s.run[id]
		s.mu.Unlock()
		if pr != nil && pr.scaler() != nil {
			return pr.scaler()
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("profile %s not running", id)
	return nil
}

func running(s *supervisor) map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for id := range s.run {
		out[id] = true
	}
	return out
}

func TestSupervisorAddChangeRemove(t *testing.T) {
	s, pools, _ := newTestSupervisor(t)
	a := supProfile("a", 2)
	s.startProfile(a)
	scA := waitScaler(t, s, "a")

	// live change: same scaler instance, new values
	a2 := supProfile("a", 2)
	a2.Config.MinRunners = 1
	s.apply(&config.Resolved{Profiles: []config.Profile{a2}}, []string{"profiles.a.minRunners"})
	if waitScaler(t, s, "a") != scA {
		t.Fatal("a live change must not restart the profile")
	}

	// added profile b
	b := supProfile("b", 1)
	s.apply(&config.Resolved{Profiles: []config.Profile{a2, b}}, []string{"profiles.b.url"})
	waitScaler(t, s, "b")

	// profile-class change of b (labels): b restarts, a untouched
	scB := waitScaler(t, s, "b")
	b2 := supProfile("b", 1)
	b2.Config.Labels = []string{"new"}
	s.apply(&config.Resolved{Profiles: []config.Profile{a2, b2}}, []string{"profiles.b.labels"})
	if waitScaler(t, s, "b") == scB || waitScaler(t, s, "a") != scA {
		t.Fatal("only b restarts")
	}

	// removed profile a
	s.apply(&config.Resolved{Profiles: []config.Profile{b2}}, []string{"profiles.a.url"})
	if r := running(s); r["a"] || !r["b"] {
		t.Fatalf("a removed: %v", r)
	}
	_ = pools
}

func TestSupervisorPreflightFailureKeepsOthers(t *testing.T) {
	s, _, _ := newTestSupervisor(t)
	s.startProfile(supProfile("a", 1))
	waitScaler(t, s, "a")
	s.start = func(context.Context, config.Profile) (readyProfile, error) {
		return readyProfile{}, context.DeadlineExceeded
	}
	s.apply(&config.Resolved{Profiles: []config.Profile{supProfile("a", 1), supProfile("c", 1)}}, []string{"profiles.c.url"})
	if r := running(s); !r["a"] || r["c"] {
		t.Fatalf("failed preflight: %v", r)
	}
}

func TestSupervisorSubscribeGlobalMax(t *testing.T) {
	s, _, _ := newTestSupervisor(t)
	rl := &reloader{effective: configuration.NewStatic(nil), cur: &config.Resolved{GlobalMax: 3}}
	s.subscribe(rl)
	rl.effective.Replace(map[string]any{"global": map[string]any{"maxRunners": "3"}})
	if s.d.budget.Limit() != 3 {
		t.Fatalf("budget %d", s.d.budget.Limit())
	}
}

func TestProfilesNeeding(t *testing.T) {
	got := profilesNeeding([]string{"profiles.a.labels", "profiles.b.minRunners", "profiles.c.maxRunners", "user"}, config.ReloadProfile)
	if !got["a"] || got["b"] || !got["c"] || len(got) != 2 {
		t.Fatal(got)
	}
}
