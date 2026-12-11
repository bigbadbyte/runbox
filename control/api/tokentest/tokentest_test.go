package tokentest

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"testing"

	"github.com/bigbadbyte/runbox/control/api"
)

func TestMemory(t *testing.T) { Contract(t, &Memory{}, "") }

type recorder struct{ failed bool }

func (r *recorder) Helper()      {}
func (r *recorder) Fatal(...any) { r.failed = true; runtime.Goexit() }

func fails(f func(T)) bool {
	r := &recorder{}
	done := make(chan struct{})
	go func() { defer close(done); f(r) }()
	<-done
	return r.failed
}

var errFault = errors.New("fault")

// faulty is Memory with one fault switched on.
type faulty struct {
	Memory
	fault string
}

func (f *faulty) Authenticate(r *http.Request) (api.Principal, error) {
	p, err := f.Memory.Authenticate(r)
	switch {
	case f.fault == "auth":
		return api.Principal{}, errFault
	case f.fault == "any token" && err != nil:
		return api.Principal{Name: "x"}, nil
	}
	return p, err
}

func (f *faulty) List(ctx context.Context) ([]api.TokenInfo, error) {
	if f.fault == "list" {
		return nil, nil
	}
	return f.Memory.List(ctx)
}

func (f *faulty) Issue(ctx context.Context, name string, scopes []api.Scope) (string, error) {
	switch {
	case f.fault == "issue":
		return "", errFault
	case f.fault == "lax" && name != "ops":
		return "t", nil
	case f.fault == "dups" && name == "ops":
		_ = f.Memory.Revoke(ctx, name)
	}
	return f.Memory.Issue(ctx, name, scopes)
}

func (f *faulty) Revoke(ctx context.Context, name string) error {
	switch {
	case f.fault == "revoke":
		return errFault
	case f.fault == "revoke unknown" && name == "nobody":
		return errFault
	case f.fault == "keeps":
		return nil
	}
	return f.Memory.Revoke(ctx, name)
}

// The checks catch stores that fail, lie or accept what they shouldn't.
func TestChecksCatchFaults(t *testing.T) {
	for _, fault := range []string{"auth", "any token", "list", "issue", "lax", "dups", "revoke", "revoke unknown", "keeps"} {
		if !fails(func(t T) { Contract(t, &faulty{fault: fault}, "") }) {
			t.Errorf("%s: not caught", fault)
		}
	}
	if !fails(func(t T) { Contract(t, &Memory{}, "bad") }) {
		t.Error("a refused scope accepted: not caught")
	}
}
