package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/regcache"
)

func dur(d time.Duration) *config.Duration { return &config.Duration{Duration: d} }

func ptr[T any](v T) *T { return &v }

// rulesCache: two pins, a TTL/stale rule, a no-cache rule and a duplicate.
func rulesCache() config.RegistryCacheConfig {
	var g config.RegistryCacheConfig
	g.Eviction.MaxAge = config.Duration{Duration: time.Hour}
	g.StaleMaxAge = config.Duration{Duration: 2 * time.Hour}
	g.StaleOnError = true
	g.Rules = []config.CacheRule{
		{Match: "^ghcr.io/", Eviction: &config.RuleEviction{Pin: true}},
		{Match: "^docker.io/", Eviction: &config.RuleEviction{MaxAge: dur(time.Minute)}, StaleMaxAge: dur(time.Hour),
			UpstreamTimeout: dur(time.Second), StaleOnError: ptr(true)},
		{Match: "^quay.io/", Cache: ptr(false), StaleOnError: ptr(false)},
		{Match: "^ghcr.io/"},
	}
	return g
}

func TestCacheRules(t *testing.T) {
	r := cacheRules(rulesCache())
	if r.Default.Rule != regcache.DefaultRule || r.Default.MaxAge != time.Hour || len(r.List) != 4 {
		t.Fatalf("%+v", r)
	}
	if !r.List[0].Pin || r.List[1].MaxAge != time.Minute || r.List[1].StaleMaxAge != time.Hour ||
		r.List[1].UpstreamTimeout != time.Second || !r.List[2].NoCache || r.List[3].NoCache {
		t.Fatalf("%+v", r.List)
	}
	if s := r.For("ghcr.io/a/b"); !s.Pin {
		t.Fatalf("ghcr: %+v", s)
	}
}

func TestRuleWarnings(t *testing.T) {
	w := strings.Join(ruleWarnings(rulesCache()), "\n")
	for _, want := range []string{"rules[1] (^docker.io/): staleMaxAge 1h0m0s > maxAge 1m0s", "rules[3] (^ghcr.io/) never applies: rules[0]"} {
		if !strings.Contains(w, want) {
			t.Errorf("missing %q in:\n%s", want, w)
		}
	}
	for _, not := range []string{"rules[0] (", "rules[2] ("} {
		if strings.Contains(w, not) {
			t.Errorf("unexpected %q in:\n%s", not, w)
		}
	}
	if ruleWarnings(config.RegistryCacheConfig{}) != nil {
		t.Fatal("no rules, no warnings")
	}
}

// pinnedCache: a cache dir holding one pinned manifest of n bytes.
func pinnedCache(t *testing.T, n int) config.RegistryCacheConfig {
	t.Helper()
	g := cacheRes(t).RegistryCache
	g.Rules = []config.CacheRule{{Match: ".*", Eviction: &config.RuleEviction{Pin: true}}}
	s, err := regcache.OpenStore(g.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(strings.Repeat("m", n))
	if err := s.PutManifest(digest(body), "application/json", "ghcr.io/a/b", body, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveMeta(true); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestCheckPins(t *testing.T) {
	g := pinnedCache(t, 3000)
	g.Storage.Limit, g.Storage.Cap = "2000", "hard"
	if _, err := openCache(g, discard()); err == nil || !strings.Contains(err.Error(), "pinned images already hold") {
		t.Fatalf("hard cap: %v", err)
	}
	g.Storage.Cap = "soft"
	g.Storage.Limit = "5000"
	buf := &syncBuf{}
	cs, err := openCache(g, slog.New(slog.NewTextHandler(buf, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "more than half") {
		t.Fatalf("log:\n%s", buf)
	}
	_, pinned := cs.ev.Usage()
	if pinned != 3000 {
		t.Fatalf("pinned %d", pinned)
	}
	g.Eviction.Strategy = "bogus"
	if _, err := openCache(g, discard()); err == nil {
		t.Fatal("bad strategy must fail")
	}
}

// The sweeper runs on its interval and when the hard cap refuses a write.
func TestSweepLoop(t *testing.T) {
	g := pinnedCache(t, 10)
	g.Rules = nil
	g.Eviction.MaxAge = config.Duration{Duration: time.Nanosecond}
	g.Eviction.Strategy = "ttl"
	buf := &syncBuf{}
	log := slog.New(slog.NewTextHandler(buf, nil))
	cs, err := openCache(g, log)
	if err != nil {
		t.Fatal(err)
	}
	cs.gw = regcache.New(regcache.Options{Registries: []string{"ghcr.io"}, Room: cs.ev.Room, Tags: cs.tags}, cs.runners, cs.store)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { cs.sweepLoop(ctx, 20*time.Millisecond, log); close(done) }()
	waitFor(t, func() bool { return cs.store.Count() == 0 })
	waitFor(t, func() bool { return strings.Contains(buf.String(), "cache sweep") })
	body := []byte("full")
	_ = cs.store.PutManifest(digest(body), "x", "ghcr.io/a/b", body, func(int64) bool { return false })
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
