package engine_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// A spec's image credentials pull its image, even the default one; without
// them the default image is Preflight's.
func TestCreateImageAuth(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	a := sandbox.RegistryAuth{Username: "u", Password: "p"}
	for _, img := range []string{"reg/app:1", "img:1"} {
		e.Auth = engine.ImageAuth{}
		name := "n-" + strings.NewReplacer(":", "", "/", "").Replace(img)
		sb, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: name, Image: img, ImageAuth: a})
		if err != nil || e.Auth != (engine.ImageAuth{Username: "u", Password: "p"}) {
			t.Fatalf("%s: %v %+v", img, err, e.Auth)
		}
		_ = sb.Remove(bg)
	}
	if !b.Features().Has(sandbox.FeatureImageAuth) {
		t.Fatal("image.auth missing")
	}
	nb := newBackend(t, e, func(c *engine.Config) { c.Engine = noAuth{e} })
	_, err := nb.Create(bg, sandbox.Spec{Owner: "o", Name: "x", Image: "reg/app:1", ImageAuth: a})
	if !errors.Is(err, sandbox.ErrUnsupported) || !strings.Contains(err.Error(), "image.auth") {
		t.Fatalf("no AuthPuller: %v", err)
	}
	_, err = b.Create(bg, sandbox.Spec{Owner: "o", Name: "y", ImageAuth: a})
	if !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("auth without image: %v", err)
	}
}
