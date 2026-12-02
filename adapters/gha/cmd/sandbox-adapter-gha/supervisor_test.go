package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// waitFor polls cond for up to 4s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 800 {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

// pools records every opened pool by profile.
type pools struct {
	mu sync.Mutex
	by map[string][]*fakePool
}

func (p *pools) open(_ context.Context, s ci.PoolSpec) (ci.Pool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fp := &fakePool{spec: s}
	p.by[s.Profile] = append(p.by[s.Profile], fp)
	return fp, nil
}

func (p *pools) count(profile string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.by[profile])
}

func (p *pools) last(profile string) *fakePool {
	p.mu.Lock()
	defer p.mu.Unlock()
	ps := p.by[profile]
	return ps[len(ps)-1]
}

func rewrite(t *testing.T, path, extra string) {
	t.Helper()
	doc := "url: https://github.com/acme\nname: acme\ntoken: tok\n" + extra
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A running daemon reloads its -config: an added profile starts, a
// profile-class change restarts that profile, a live change updates it in
// place, a removed profile stops and its scale set is deleted once its
// runners are gone, and a root-phase change ends the run for a restart.
func TestReloadProfiles(t *testing.T) {
	old := removePoll
	removePoll = 10 * time.Millisecond
	t.Cleanup(func() { removePoll = old })
	e := newEngine()
	d := testDeps(e)
	pp := &pools{by: map[string][]*fakePool{}}
	d.openPool = pp.open
	cfg := writeConfig(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error)
	go func() {
		done <- run(ctx, []string{"-config", cfg, "--config.interval", "20ms", "-kill-busy-on-exit"}, &strings.Builder{}, d)
	}()
	waitFor(t, "root runner", func() bool { return len(e.Runs()) == 1 })

	rewrite(t, cfg, auxYAML)
	waitFor(t, "aux started", func() bool { return pp.count("big") == 1 && len(e.Runs()) == 2 })

	rewrite(t, cfg, "maxRunners: 3\n"+auxYAML) // aux inherits it: both restart
	waitFor(t, "profiles restarted", func() bool { return pp.count("default") == 2 && pp.count("big") == 2 })

	rewrite(t, cfg, "maxRunners: 3\nrunner: {image: example.org/runner:2}\n"+auxYAML)
	waitFor(t, "image pulled", func() bool { _, _, err := e.ImageInfo(ctx, "example.org/runner:2"); return err == nil })

	rewrite(t, cfg, "maxRunners: 3\nrunner: {image: example.org/runner:2}\n")
	waitFor(t, "aux scale set deleted", func() bool { return pp.last("big").deleted.Load() })

	rewrite(t, cfg, "maxRunners: 3\nrunner: {image: example.org/runner:2}\nnetwork: {allow: [10.9.0.0/16]}\n")
	select {
	case err := <-done:
		var code exitCode
		if !errors.As(err, &code) || int(code) != restartCode {
			t.Fatalf("restart: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no restart")
	}
	if pp.count("default") != 2 || pp.count("big") != 2 {
		t.Fatalf("pools reopened: default %d big %d", pp.count("default"), pp.count("big"))
	}
}

// A live image that can't be pulled keeps the profile's previous settings;
// an invalid document keeps the running config.
func TestReloadRefusals(t *testing.T) {
	e := newEngine()
	d := testDeps(e)
	d.newEngine = func() (engine.Engine, error) { return denyPull{e}, nil }
	pp := &pools{by: map[string][]*fakePool{}}
	d.openPool = pp.open
	cfg := writeConfig(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- run(ctx, []string{"-config", cfg, "--config.interval", "20ms"}, &strings.Builder{}, d) }()
	waitFor(t, "root runner", func() bool { return len(e.Runs()) == 1 })
	rewrite(t, cfg, "runner: {image: example.org/runner:bad}\n")
	time.Sleep(100 * time.Millisecond)
	rewrite(t, cfg, "maxRunners: nope\n")
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if pp.count("default") != 1 {
		t.Fatalf("pool reopened %d", pp.count("default"))
	}
}

// denyPull refuses every "bad" image.
type denyPull struct{ *sandboxtest.Engine }

func (p denyPull) EnsureImage(ctx context.Context, ref string) error {
	if strings.HasSuffix(ref, ":bad") {
		return errors.New("pull denied")
	}
	return p.Engine.EnsureImage(ctx, ref)
}

func TestProfilesNeeding(t *testing.T) {
	got := profilesNeeding([]string{"profiles.a.maxRunners", "profiles.b.minRunners", "logLevel", "profiles.c.url"}, config.ReloadProfile)
	if len(got) != 2 || !got["a"] || !got["c"] {
		t.Fatalf("got %v", got)
	}
	if reasonOf(map[string]bool{"a": true}, "a") == reasonOf(nil, "a") {
		t.Fatal("reasons")
	}
}

func TestGrowCloneImages(t *testing.T) {
	res := resolved(t, "volumes: {data: {mountPath: /data, source: {clone: {uri: /srv/c, image: {size: 2G}}}}}\n"+auxYAML)
	var grown []string
	grow := func(im diskimg.Image) (string, error) {
		grown = append(grown, im.File)
		if len(grown) > 1 {
			return "", errors.New("shrink")
		}
		return "grown", nil
	}
	growCloneImages(res, grow, d0().log)
	if len(grown) != 1 {
		t.Fatalf("grown %v (each image once)", grown)
	}
	if !changedImageSize([]string{"profiles.default.volumes.data.source.clone.image.size"}) || changedImageSize([]string{"logLevel"}) {
		t.Fatal("changedImageSize")
	}
	if d0().growImage() == nil {
		t.Fatal("default grow")
	}
}

func d0() deps { return testDeps(newEngine()) }
