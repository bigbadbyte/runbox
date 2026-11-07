package regcache

import (
	"net/http"
	"testing"
	"time"
)

// upstream gone after successful pulls: public image served to anyone,
// private one only to the runner that pulled it, never to others.
func TestStaleOnErrorDuringOutage(t *testing.T) {
	pub := newFixture(t, "", nil)
	pub.up.push(t, "lib/app", "1")
	pub.runners.Register(tokA)
	pub.runners.Register(tokB)
	if _, code := pub.pull(t, tokA, "lib/app", "1"); code != 200 {
		t.Fatalf("warm-up: %d", code)
	}
	pub.up.srv.Close()
	if _, code := pub.pull(t, tokA, "lib/app", "1"); code != 200 {
		t.Fatalf("public image during outage, same runner: %d", code)
	}
	if _, code := pub.pull(t, tokB, "lib/app", "1"); code != 200 {
		t.Fatalf("public image during outage, other runner: %d", code)
	}
	if pub.gw.Stats().StaleServed.Load() < 2 {
		t.Fatal("stale serves not counted")
	}
	if _, code := pub.pull(t, tokA, "lib/never-pulled", "1"); code == 200 {
		t.Fatal("uncached image served during outage")
	}
}

func TestStaleOnErrorPrivateOnlyForRunnerThatPulled(t *testing.T) {
	f := newFixture(t, "basic", nil)
	f.up.push(t, "team/secret", "1")
	f.runners.Register(tokA)
	f.runners.Register(tokB)
	f.runners.SetCreds(tokA, f.up.host, Creds{Username: goodUser, Secret: goodPass})
	if _, code := f.pull(t, tokA, "team/secret", "1"); code != 200 {
		t.Fatalf("warm-up: %d", code)
	}
	if _, public := f.gw.o.Tags.Public(mustDigest(t, f, "team/secret", "1")); public {
		t.Fatal("credentialed fetch must not mark the image public")
	}
	f.up.srv.Close()
	if _, code := f.pull(t, tokA, "team/secret", "1"); code != 200 {
		t.Fatalf("private image during outage for the runner that pulled it: %d", code)
	}
	if _, code := f.pull(t, tokB, "team/secret", "1"); code == 200 {
		t.Fatal("private image served to another runner during outage")
	}
}

// 401/403/404 are decisions, never outages: no stale fallback.
func TestNoStaleOnRefusal(t *testing.T) {
	f := newFixture(t, "basic", nil)
	f.up.push(t, "team/secret", "1")
	f.runners.Register(tokA)
	f.runners.SetCreds(tokA, f.up.host, Creds{Username: goodUser, Secret: goodPass})
	if _, code := f.pull(t, tokA, "team/secret", "1"); code != 200 {
		t.Fatal("warm-up")
	}
	f.runners.DeleteCreds(tokA, f.up.host) // logout: upstream now says 401
	if _, code := f.pull(t, tokA, "team/secret", "1"); code != 401 {
		t.Fatalf("refusal must win over cache, got %d", code)
	}
	if f.gw.Stats().StaleServed.Load() != 0 {
		t.Fatal("stale served on a refusal")
	}
}

func TestStaleMaxAgeAndDisabled(t *testing.T) {
	f := newFixture(t, "", nil)
	f.up.push(t, "lib/app", "1")
	f.runners.Register(tokA)
	if _, code := f.pull(t, tokA, "lib/app", "1"); code != 200 {
		t.Fatal("warm-up")
	}
	f.up.srv.Close()
	f.gw.o.StaleMaxAge = time.Nanosecond
	time.Sleep(time.Millisecond)
	if _, code := f.pull(t, tokA, "lib/app", "1"); code == 200 {
		t.Fatal("stale entry older than max age served")
	}
	f.gw.o.StaleMaxAge = time.Hour
	f.gw.o.StaleOnError = false
	if _, code := f.pull(t, tokA, "lib/app", "1"); code == 200 {
		t.Fatal("served stale with StaleOnError disabled")
	}
}

func TestTagsPersistAndForget(t *testing.T) {
	dir := t.TempDir()
	tg, _ := OpenTags(dir, nil)
	tg.Resolved("ghcr.io", "a/b", "1", "sha256:"+string(make([]byte, 0))+"aa", true)
	tg2, _ := OpenTags(dir, nil)
	if d, _, ok := tg2.Lookup("ghcr.io", "a/b", "1"); !ok || d == "" {
		t.Fatal("tag not persisted")
	}
	if _, ok := tg2.Public(d0(tg2)); !ok {
		t.Fatal("public marker not persisted")
	}
	tg2.Forget(map[string]bool{d0(tg2): true})
	if _, _, ok := tg2.Lookup("ghcr.io", "a/b", "1"); ok {
		t.Fatal("forget did not drop tag")
	}
}

func d0(t *Tags) string {
	d, _, _ := t.Lookup("ghcr.io", "a/b", "1")
	return d
}

func mustDigest(t *testing.T, f *fixture, repo, tag string) string {
	t.Helper()
	d, _, ok := f.gw.o.Tags.Lookup(f.up.host, repo, tag)
	if !ok {
		t.Fatal("tag not recorded")
	}
	return d
}

var _ = http.StatusOK
