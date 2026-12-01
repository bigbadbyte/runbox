package sandboxtest_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func TestEngineKeeper(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{}
	if _, _, err := e.ImageInfo(ctx, "img"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	if err := e.EnsureImageAuth(ctx, "img", engine.ImageAuth{Username: "u"}); err != nil || e.Auth.Username != "u" {
		t.Fatal(err)
	}
	e.PutImage("img", sandboxtest.Image{ID: "sha256:x", Labels: map[string]string{"a": "b"}})
	if id, l, err := e.ImageInfo(ctx, "img"); err != nil || id != "sha256:x" || l["a"] != "b" {
		t.Fatalf("%q %v %v", id, l, err)
	}
	if _, err := e.Run(ctx, engine.Container{Name: "c", Image: "img", Volumes: []engine.NamedVolume{{Name: "v", Target: "/v"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Commit(ctx, "c", "kept", map[string]string{"base": "sha256:x"}); err != nil {
		t.Fatal(err)
	}
	if img := e.Images()["kept"]; img.From != "img" || img.Labels["base"] != "sha256:x" {
		t.Fatalf("%+v", img)
	}
	if err := e.Commit(ctx, "gone", "x", nil); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	if !slices.Equal(e.Volumes(), []string{"v"}) {
		t.Fatal(e.Volumes())
	}
	for _, op := range []func() error{
		func() error { return e.RemoveImage(ctx, "kept") }, func() error { return e.RemoveVolume(ctx, "v") },
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
		if err := op(); !errors.Is(err, engine.ErrNotFound) {
			t.Fatal(err)
		}
	}
	boom := errors.New("boom")
	e.Errs = map[string]error{"imageinfo": boom, "commit": boom, "rmi": boom, "rmvolume": boom, "image": boom}
	if _, _, err := e.ImageInfo(ctx, "img"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	for _, err := range []error{e.Commit(ctx, "c", "k", nil), e.RemoveImage(ctx, "img"), e.RemoveVolume(ctx, "v"), e.EnsureImage(ctx, "x")} {
		if !errors.Is(err, boom) {
			t.Fatal(err)
		}
	}
}
