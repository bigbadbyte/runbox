package scaler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// fakeCache records registry cache calls.
type fakeCache struct {
	mu         sync.Mutex
	reg, unreg []string
	err        error
}

func (c *fakeCache) Register(_ context.Context, t string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reg = append(c.reg, t)
	return c.err
}

func (c *fakeCache) Unregister(_ context.Context, t string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unreg = append(c.unreg, t)
	return c.err
}

func (c *fakeCache) calls() (reg, unreg []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reg), slices.Clone(c.unreg)
}

// cacheFixture: tokens tok-1, tok-2, ...; the hub keeps TOKEN as a label.
func cacheFixture(t *testing.T, fc *fakeCache, changes *atomic.Int64) *fixture {
	var n atomic.Int64
	return newFixture(t, func(o *Options, c *hub.Config) {
		o.Cache = Cache{Client: fc,
			Env:      func(tok string) map[string]string { return map[string]string{"TOKEN": tok} },
			NewToken: func() string { return "tok-" + string(rune('0'+n.Add(1))) },
		}
		o.OnChange = func() { changes.Add(1) }
		labelTokens(c)
	})
}

func labelTokens(c *hub.Config) {
	p := c.Profiles["gha"]
	p.Prepare = func(_ context.Context, _ hub.Resolved, s *sandbox.Spec) error {
		for _, kv := range s.Env {
			if tok, ok := strings.CutPrefix(kv, "TOKEN="); ok {
				s.Labels = map[string]string{LabelCacheToken: tok}
			}
		}
		return nil
	}
	c.Profiles["gha"] = p
}

// Each runner registers its own token before it starts and unregisters it
// when gone; adopted runners re-register the token from their label.
func TestCacheTokens(t *testing.T) {
	fc, changes := &fakeCache{}, &atomic.Int64{}
	f := cacheFixture(t, fc, changes)
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	if got := f.sc.CacheTokens(); !slices.Equal(got, []string{"tok-1", "tok-2"}) {
		t.Fatalf("tokens %v", got)
	}
	if reg, _ := fc.calls(); !slices.Equal(reg, []string{"tok-1", "tok-2"}) || changes.Load() != 2 {
		t.Fatalf("registered %v, changes %d", reg, changes.Load())
	}
	f.hub.Close()
	cfg := f.hubConfig()
	labelTokens(&cfg)
	f.startHub(cfg)
	f.sc = f.newScaler()
	if n, err := f.sc.Adopt(bg); err != nil || n != 2 {
		t.Fatalf("adopt %d %v", n, err)
	}
	if reg, _ := fc.calls(); len(reg) != 4 || !slices.Equal(f.sc.CacheTokens(), []string{"tok-1", "tok-2"}) {
		t.Fatalf("re-registered %v tokens %v", reg, f.sc.CacheTokens())
	}
	f.sc.Shutdown(bg, true)
	_, unreg := fc.calls()
	slices.Sort(unreg)
	if !slices.Equal(unreg, []string{"tok-1", "tok-2"}) {
		t.Fatalf("unregistered %v", unreg)
	}
}

// A failed create unregisters the token at once; an unreachable cache
// never stops a runner.
func TestCacheFailures(t *testing.T) {
	fc := &fakeCache{err: errors.New("cache down")}
	f := cacheFixture(t, fc, &atomic.Int64{})
	f.sc.SetOnline(true)
	f.backend.CreateErr = errors.New("no runtime")
	f.event(ci.Event{Demand: 1})
	if _, unreg := fc.calls(); !slices.Equal(unreg, []string{"tok-1"}) {
		t.Fatalf("unregister after failed create: %v", unreg)
	}
	f.backend.CreateErr = nil
	f.event(ci.Event{Demand: 1})
	if len(f.names()) != 1 || !slices.Equal(f.sc.CacheTokens(), []string{"tok-2"}) {
		t.Fatalf("runner with cache down: %v %v", f.names(), f.sc.CacheTokens())
	}
	f.hub.Close()
	cfg := f.hubConfig()
	labelTokens(&cfg)
	f.startHub(cfg)
	f.sc = f.newScaler()
	if n, err := f.sc.Adopt(bg); err != nil || n != 1 || !slices.Equal(f.sc.CacheTokens(), []string{"tok-2"}) {
		t.Fatalf("adopt with cache down: %d %v", n, err)
	}
}

// Without a cache: no tokens, no env change.
func TestNoCache(t *testing.T) {
	f := newFixture(t, nil)
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	if got := f.sc.CacheTokens(); len(got) != 0 {
		t.Fatalf("tokens %v", got)
	}
	if env, tok := f.sc.cacheEnvLocked(bg, "x", nil); env != nil || tok != "" {
		t.Fatal("env without cache")
	}
	if tok := f.sc.adoptCache(bg, "x", map[string]string{LabelCacheToken: "t"}); tok != "" {
		t.Fatal("adopt without cache")
	}
}
