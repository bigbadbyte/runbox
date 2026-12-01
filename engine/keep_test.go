package engine_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

const keptRef = "sandbox-keep/o.k:latest"

func keptSpec(name string) sandbox.Spec {
	return sandbox.Spec{Owner: "o", Name: name, Keep: sandbox.Keep{Key: "k", Volumes: []sandbox.KeepVolume{{Name: "docker", Target: "/var/lib/docker"}}}}
}

// keepBackend is a backend whose default image img:1 is local (Preflight
// would have pulled it).
func keepBackend(t *testing.T, e *sandboxtest.Engine, mutate func(*engine.Config)) *engine.Backend {
	t.Helper()
	if err := e.EnsureImage(bg, "img:1"); err != nil {
		t.Fatal(err)
	}
	return newBackend(t, e, mutate)
}

func lastRun(e *sandboxtest.Engine) engine.Container {
	r := e.Runs()
	return r[len(r)-1]
}

// A kept sandbox's root is committed on removal and the next one starts
// from it; its volume is named per owner and key and survives.
func TestKeepRoundTrip(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := keepBackend(t, e, nil)
	if !b.Features().Has(sandbox.FeatureKeep) {
		t.Fatal("keep not offered by a Keeper engine")
	}
	sb, err := b.Create(bg, keptSpec("a"))
	if err != nil {
		t.Fatal(err)
	}
	c := lastRun(e)
	if c.Image != "img:1" || c.Labels[engine.LabelKeep] != "k" || c.Labels[engine.LabelKeepBase] != "sha256:img:1" {
		t.Fatalf("first run %+v", c)
	}
	if want := []engine.NamedVolume{{Name: "sandbox-keep-o.k-docker", Target: "/var/lib/docker"}}; !slices.Equal(c.Volumes, want) {
		t.Fatalf("volumes %+v", c.Volumes)
	}
	if err := sb.Remove(bg); err != nil {
		t.Fatal(err)
	}
	img, ok := e.Images()[keptRef]
	if !ok || img.Labels[engine.LabelKeepBase] != "sha256:img:1" || len(img.Labels) != 1 || img.From != "img:1" {
		t.Fatalf("kept image %+v (all %v)", img, e.Images())
	}
	if _, err := b.Create(bg, keptSpec("b")); err != nil {
		t.Fatal(err)
	}
	if c := lastRun(e); c.Image != keptRef || c.Labels[engine.LabelKeepBase] != "sha256:img:1" {
		t.Fatalf("second run %+v", c)
	}
	if v := e.Volumes(); !slices.Equal(v, []string{"sandbox-keep-o.k-docker"}) {
		t.Fatalf("volumes %v", v)
	}
}

// State kept on another base image is dropped and the sandbox starts over.
func TestKeepStaleBaseStartsOver(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := keepBackend(t, e, func(c *engine.Config) { c.KeepPrefix = "gha-sticky" })
	e.PutImage("gha-sticky/o.k:latest", sandboxtest.Image{ID: "sha256:old", Labels: map[string]string{engine.LabelKeepBase: "sha256:other"}})
	if _, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "a", Keep: sandbox.Keep{Key: "k"}}); err != nil {
		t.Fatal(err)
	}
	if c := lastRun(e); c.Image != "img:1" {
		t.Fatalf("started from stale state: %+v", c)
	}
	if _, ok := e.Images()["gha-sticky/o.k:latest"]; ok {
		t.Fatal("stale state not dropped")
	}
}

// A failed commit fails the removal: the container stays.
func TestKeepCommitFailureKeepsContainer(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := keepBackend(t, e, nil)
	sb, err := b.Create(bg, keptSpec("a"))
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("disk full")
	e.Errs = map[string]error{"commit": boom}
	if err := sb.Remove(bg); !errors.Is(err, boom) || !strings.Contains(err.Error(), "keep state of") {
		t.Fatalf("remove: %v", err)
	}
	if infos, _ := b.List(bg, "o"); len(infos) != 1 {
		t.Fatalf("container gone: %v", infos)
	}
	e.Errs = nil
	if err := sb.Remove(bg); err != nil {
		t.Fatal(err)
	}
}

func TestKeepStartErrors(t *testing.T) {
	for op, want := range map[string]string{"imageinfo": "inspect img:1", "rmi": "reset k"} {
		e := &sandboxtest.Engine{}
		b := keepBackend(t, e, nil)
		e.PutImage(keptRef, sandboxtest.Image{ID: "x", Labels: map[string]string{engine.LabelKeepBase: "stale"}})
		boom := errors.New("boom")
		e.Errs = map[string]error{op: boom}
		if _, err := b.Create(bg, keptSpec("a")); !errors.Is(err, boom) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", op, err)
		}
	}
}

// failKept fails ImageInfo for the kept ref only.
type failKept struct {
	*sandboxtest.Engine
	err error
}

func (f failKept) ImageInfo(ctx context.Context, ref string) (string, map[string]string, error) {
	if ref == keptRef {
		return "", nil, f.err
	}
	return f.Engine.ImageInfo(ctx, ref)
}

func TestKeepKeptImageInspectError(t *testing.T) {
	e := &sandboxtest.Engine{}
	boom := errors.New("daemon down")
	b := keepBackend(t, e, func(c *engine.Config) { c.Engine = failKept{e, boom} })
	if _, err := b.Create(bg, keptSpec("a")); !errors.Is(err, boom) || !strings.Contains(err.Error(), "inspect "+keptRef) {
		t.Fatal(err)
	}
}

func TestReset(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := keepBackend(t, e, nil)
	sb, err := b.Create(bg, keptSpec("a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Remove(bg); err != nil {
		t.Fatal(err)
	}
	k := keptSpec("").Keep
	if err := b.Reset(bg, "o", k); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Images()[keptRef]; ok || len(e.Volumes()) != 0 {
		t.Fatalf("left %v %v", e.Images(), e.Volumes())
	}
	if err := b.Reset(bg, "o", k); err != nil {
		t.Fatalf("reset of nothing: %v", err)
	}
	if err := b.Reset(bg, "O!", k); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("bad owner: %v", err)
	}
	boom := errors.New("boom")
	e.Errs = map[string]error{"rmvolume": boom}
	e.PutImage(keptRef, sandboxtest.Image{ID: "x"})
	if err := b.Reset(bg, "o", k); !errors.Is(err, boom) {
		t.Fatalf("volume error: %v", err)
	}
}

// bareEngine hides the fake's Keeper.
type bareEngine struct{ engine.Engine }

func TestKeepNeedsKeeper(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := keepBackend(t, e, func(c *engine.Config) { c.Engine = bareEngine{e} })
	if b.Features().Has(sandbox.FeatureKeep) {
		t.Fatal("keep offered without a Keeper")
	}
	var ue *sandbox.UnsupportedError
	if _, err := b.Create(bg, keptSpec("a")); !errors.As(err, &ue) {
		t.Fatalf("create: %v", err)
	}
	if err := b.Reset(bg, "o", sandbox.Keep{Key: "k"}); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("reset: %v", err)
	}
}

// A container labelled kept by hand, under an engine that can't keep,
// can't be removed silently without its state.
func TestKeepRemoveWithoutKeeper(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := keepBackend(t, e, nil)
	sb, err := b.Create(bg, keptSpec("a"))
	if err != nil {
		t.Fatal(err)
	}
	bare := keepBackend(t, e, func(c *engine.Config) { c.Engine = bareEngine{e} })
	adopted, err := bare.Adopt(bg, sb.ID(), "o")
	if err != nil {
		t.Fatal(err)
	}
	if err := adopted.Remove(bg); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("remove: %v", err)
	}
}
