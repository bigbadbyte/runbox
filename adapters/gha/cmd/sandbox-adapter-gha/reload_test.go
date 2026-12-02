package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/configuration"
)

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// obsCount counts reload results.
type obsCount struct {
	mu sync.Mutex
	n  map[string]int
}

func (o *obsCount) ConfigReload(r string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n == nil {
		o.n = map[string]int{}
	}
	o.n[r]++
}

func (o *obsCount) get(r string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.n[r]
}

const reloadBase = "url: https://github.com/acme\nname: acme\ntoken: tok\nmaxRunners: 2\n"

func reloadFixture(t *testing.T) (*reloader, string, *obsCount) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, path, reloadBase)
	doc := configuration.NewReloadable(configuration.WithWholeSource(fileSource(path)))
	if err := doc.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	resolve := docResolver(nil, fakeEnv())
	b, _ := yamlOf(doc)
	first, err := resolve(b)
	if err != nil {
		t.Fatal(err)
	}
	r := newReloader(doc, resolve, first, discard())
	obs := &obsCount{}
	r.obs = obs
	return r, path, obs
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReloaderApplies(t *testing.T) {
	r, path, obs := reloadFixture(t)
	var keys []string
	r.effective.OnChange([]string{"profiles"}, func(c configuration.Change) { keys = c.Keys })
	writeFile(t, path, strings.Replace(reloadBase, "maxRunners: 2", "maxRunners: 5", 1))
	if err := r.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.current().Profiles[0].MaxRunners != 5 || len(keys) != 1 || keys[0] != "profiles.default.maxRunners" || obs.get("applied") != 1 {
		t.Fatalf("applied: keys=%v obs=%v", keys, obs.n)
	}
	if err := r.load(context.Background()); err != nil || obs.get("unchanged") != 1 {
		t.Fatalf("unchanged: %v %v", err, obs.n)
	}
	// a document change that resolves to the same config
	writeFile(t, path, strings.Replace(reloadBase, "maxRunners: 2", "maxRunners: 5", 1)+"# note\nlabels: [self-hosted, linux, x64]\n")
	_ = r.load(context.Background())
	if obs.get("applied") != 1 {
		t.Fatalf("same effective config applied: %v", obs.n)
	}
}

func TestReloaderKeepsCurrent(t *testing.T) {
	r, path, obs := reloadFixture(t)
	writeFile(t, path, reloadBase+"minRunners: 9\n")
	_ = r.load(context.Background())
	if r.current().Profiles[0].MaxRunners != 2 || obs.get("invalid") != 1 || r.effective.Get("profiles.default.minRunners") != "0" {
		t.Fatalf("invalid applied: %v", obs.n)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := r.load(context.Background()); err == nil || obs.get("error") != 1 || r.current().Profiles[0].MaxRunners != 2 {
		t.Fatalf("fetch error: %v %v", err, obs.n)
	}
	nopObserver{}.ConfigReload("x")
}

func TestClassify(t *testing.T) {
	got := classify([]string{"profiles.a.maxRunners: 1 -> 2", "+profiles.a.labels: x", "-user: x", "global.maxRunners: 1 -> 2"})
	if strings.Join(got, ",") != "live,profile,restart" {
		t.Fatal(got)
	}
	if reloadClassOf("profiles.a.volumes.shared.hostPath") != config.ReloadRestart || reloadClassOf("global.minRunners") != config.ReloadLive {
		t.Fatal("class")
	}
	if reloadClassOf("logLevel") != config.ReloadLive {
		t.Fatal("logLevel")
	}
	if diffKey("+a.b: x") != "a.b" || diffKey("a.b: 1 -> 2") != "a.b" {
		t.Fatal("diffKey")
	}
}

func TestDocSources(t *testing.T) {
	if s := fileSource(""); s.Name() != "none" {
		t.Fatal(s.Name())
	}
	if b, v, err := (emptySource{}).Fetch(context.Background()); b != nil || v != "empty" || err != nil {
		t.Fatal(b, v, err)
	}
	if b, err := yamlOf(configuration.NewStatic(nil)); err != nil || len(b) > 3 {
		t.Fatalf("empty tree: %q %v", b, err)
	}
}

// loadFunc is a Configuration for the Reloader: only Load does anything.
func TestLoadFunc(t *testing.T) {
	n := 0
	f := loadFunc(func(context.Context) error { n++; return nil })
	_ = f.Load(context.Background())
	_, setErr := f.Set("a", 1)
	_, rmErr := f.Remove("a")
	_, has := f.Value("a")
	if n != 1 || f.Get("a") != "" || has || f.Has("a") || f.Keys("*") != nil || setErr == nil || rmErr == nil ||
		f.Sub("a") != nil || f.Snapshot() != nil {
		t.Fatal("loadFunc")
	}
	f.OnChange(nil, nil)()
}
