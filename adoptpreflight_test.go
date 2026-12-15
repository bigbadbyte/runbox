package sandbox_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

type cheapAdopt struct {
	*sandboxtest.Backend
	err error
}

func (c cheapAdopt) AdoptPreflight(context.Context) error { return c.err }

func TestAdoptPreflight(t *testing.T) {
	ctx := context.Background()
	full := errors.New("full")
	cheap := errors.New("cheap")
	if err := sandbox.AdoptPreflight(ctx, &sandboxtest.Backend{PreflightErr: full}); !errors.Is(err, full) {
		t.Fatalf("no AdoptPreflighter: want Preflight's error, got %v", err)
	}
	b := cheapAdopt{Backend: &sandboxtest.Backend{PreflightErr: full}, err: cheap}
	if err := sandbox.AdoptPreflight(ctx, b); !errors.Is(err, cheap) {
		t.Fatalf("AdoptPreflighter: want its error, got %v", err)
	}
	b.err = nil
	if err := sandbox.AdoptPreflight(ctx, b); err != nil {
		t.Fatalf("AdoptPreflighter ok: got %v", err)
	}
}
