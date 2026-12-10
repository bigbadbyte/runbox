package citest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

// pool is an in-memory ci.Pool whose faults the tests switch on.
type pool struct {
	demand     int
	n          int
	sameID     bool
	noEnv      bool
	regErr     error
	revokeErr  error
	deleteErr  error
	runErr     error
	noEvents   bool
	noDemand   bool
	acceptErrs error
}

func (p *pool) Info() ci.PoolInfo { return ci.PoolInfo{Driver: "fake"} }

func (p *pool) Run(ctx context.Context, h ci.Handler) error {
	if p.runErr != nil || p.noEvents {
		return p.runErr
	}
	for ctx.Err() == nil {
		d := p.demand
		if p.noDemand {
			d = -1
		}
		if err := h.HandleEvent(ctx, ci.Event{Demand: d}); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Millisecond):
		}
	}
	return nil
}

func (p *pool) Accept(context.Context, []string) error { return p.acceptErrs }

func (p *pool) Register(_ context.Context, name string) (ci.Registration, error) {
	if p.regErr != nil {
		return ci.Registration{}, p.regErr
	}
	p.n++
	r := ci.Registration{ID: fmt.Sprint(p.n), Env: map[string]string{"NAME": name}}
	if p.sameID {
		r.ID = "same"
	}
	if p.noEnv {
		r.Env = nil
	}
	return r, nil
}

func (p *pool) Revoke(context.Context, string) error { return p.revokeErr }
func (p *pool) Delete(context.Context) error         { return p.deleteErr }

func TestGoodPool(t *testing.T) {
	Run(t, func(*testing.T) Harness {
		p := &pool{}
		return Harness{Pool: p, Driver: "fake", AddJob: func(*testing.T) { p.demand = 1 }}
	})
}

// fakeT records the first Fatalf and stops the check there.
type fakeT struct{ msg string }

type stop struct{}

func (*fakeT) Helper() {}
func (f *fakeT) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	panic(stop{})
}

func failure(check func(T)) (msg string) {
	f := &fakeT{}
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(stop); !ok {
				panic(r)
			}
			msg = f.msg
		}
	}()
	check(f)
	return ""
}

func TestBadPools(t *testing.T) {
	Timeout = 50 * time.Millisecond
	boom := errors.New("boom")
	for _, c := range []struct {
		check func(T, ci.Pool)
		pool  *pool
		want  string
	}{
		{RegisterRevoke, &pool{regErr: boom}, "Register"},
		{RegisterRevoke, &pool{noEnv: true}, "without env"},
		{RegisterRevoke, &pool{sameID: true}, "share"},
		{RegisterRevoke, &pool{revokeErr: boom}, "Revoke"},
		{RegisterRevoke, &pool{acceptErrs: boom}, "Accept"},
		{Delete, &pool{regErr: boom}, "Register"},
		{Delete, &pool{deleteErr: boom}, "Delete"},
		{RunStops, &pool{runErr: boom}, "Run: boom"},
		{RunStops, &pool{runErr: context.Canceled}, "no event"},
		{RunStops, &pool{noEvents: true}, "no event"},
		{Demand, &pool{noDemand: true}, "no demand"},
		{Demand, &pool{}, "never showed"},
		{func(t T, p ci.Pool) { Info(t, p, "other") }, &pool{}, "want \"other\""},
	} {
		if got := failure(func(t T) { c.check(t, c.pool) }); !strings.Contains(got, c.want) {
			t.Errorf("%+v: %q, want %q", c.pool, got, c.want)
		}
	}
}
