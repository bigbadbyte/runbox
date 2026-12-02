package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
)

// -delete-scaleset deletes the scale set and exits without starting runners.
func TestDeleteScaleSet(t *testing.T) {
	e := newEngine()
	pool := &fakePool{}
	var out strings.Builder
	d := testDeps(e)
	d.stdout = &out
	d.openPool = func(_ context.Context, s ci.PoolSpec) (ci.Pool, error) { pool.spec = s; return pool, nil }
	if err := run(context.Background(), []string{"-config", writeConfig(t, ""), "-delete-scaleset", "-profile", "default"}, &strings.Builder{}, d); err != nil {
		t.Fatal(err)
	}
	if !pool.deleted.Load() || len(e.Runs()) != 0 {
		t.Fatalf("deleted %v runs %d", pool.deleted.Load(), len(e.Runs()))
	}
	if out.String() != "profile default: scale set acme deleted\n" {
		t.Fatalf("out %q", out.String())
	}
}

func TestDeleteScaleSetErrors(t *testing.T) {
	for name, open := range map[string]func(context.Context, ci.PoolSpec) (ci.Pool, error){
		"open":   func(context.Context, ci.PoolSpec) (ci.Pool, error) { return nil, errors.New("no token") },
		"delete": func(context.Context, ci.PoolSpec) (ci.Pool, error) { return &fakePool{delErr: errors.New("busy")}, nil },
	} {
		d := testDeps(newEngine())
		d.openPool = open
		err := run(context.Background(), []string{"-config", writeConfig(t, ""), "-delete-scaleset", "-profile", "default"}, &strings.Builder{}, d)
		if err == nil || !strings.Contains(err.Error(), "delete scale set acme") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
