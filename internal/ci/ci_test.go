package ci

import (
	"context"
	"errors"
	"testing"
)

type nopDriver struct{ n string }

func (d nopDriver) Name() string                               { return d.n }
func (nopDriver) Image() ImageContract                         { return ImageContract{} }
func (nopDriver) Open(context.Context, PoolSpec) (Pool, error) { return nil, nil }

func TestRegistry(t *testing.T) {
	Register(nopDriver{"zz-test"})
	if _, err := Get("zz-test"); err != nil {
		t.Fatal(err)
	}
	if _, err := Get("nope"); !errors.Is(err, ErrUnknownDriver) {
		t.Fatalf("want ErrUnknownDriver, got %v", err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate registration must panic")
		}
	}()
	Register(nopDriver{"zz-test"})
}
