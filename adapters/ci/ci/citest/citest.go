// Package citest is the contract every ci.Pool must meet (the scaler relies
// on it): a driver's tests run Run against a pool talking to a fake (or
// real) CI system.
package citest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

// T is what the checks need of a *testing.T.
type T interface {
	Helper()
	Fatalf(format string, args ...any)
}

// Harness is a fresh pool and a way to give its CI system work.
type Harness struct {
	Pool ci.Pool
	// AddJob queues one job the pool serves; Run must then report Demand ≥ 1.
	AddJob func(t *testing.T)
	// Driver is the name Info must report.
	Driver string
}

// Run checks the pool contract; open returns a fresh harness per subtest.
func Run(t *testing.T, open func(t *testing.T) Harness) {
	RunChecks(t, open)
	t.Run("RegisterRevoke", func(t *testing.T) { RegisterRevoke(t, open(t).Pool) })
	t.Run("Delete", func(t *testing.T) { Delete(t, open(t).Pool) })
}

// RunChecks are the checks of Run alone, for drivers whose Register needs
// state only Run sets up (GitHub: the scale set).
func RunChecks(t *testing.T, open func(t *testing.T) Harness) {
	t.Run("Info", func(t *testing.T) {
		h := open(t)
		Info(t, h.Pool, h.Driver)
	})
	t.Run("Demand", func(t *testing.T) {
		h := open(t)
		h.AddJob(t)
		Demand(t, h.Pool)
	})
	t.Run("RunStops", func(t *testing.T) { RunStops(t, open(t).Pool) })
}

// Info names the driver.
func Info(t T, p ci.Pool, driver string) {
	t.Helper()
	if got := p.Info(); got.Driver != driver {
		t.Fatalf("Info().Driver = %q, want %q", got.Driver, driver)
	}
}

// Delete: a pool with a runner deletes everything it registered.
func Delete(t T, p ci.Pool) {
	t.Helper()
	if _, err := p.Register(context.Background(), "citest-del"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := p.Delete(context.Background()); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

// RegisterRevoke: each runner gets its own registration with env for its
// container; revoking it (twice, or an unknown id) is no error.
func RegisterRevoke(t T, p ci.Pool) {
	t.Helper()
	ctx := context.Background()
	a, errA := p.Register(ctx, "citest-a")
	b, errB := p.Register(ctx, "citest-b")
	if errA != nil || errB != nil {
		t.Fatalf("Register: %v, %v", errA, errB)
	}
	if len(a.Env) == 0 || len(b.Env) == 0 {
		t.Fatalf("registrations without env: %+v %+v", a, b)
	}
	if a.ID != "" && a.ID == b.ID {
		t.Fatalf("two runners share registration %q", a.ID)
	}
	for _, id := range []string{a.ID, a.ID, "citest-unknown"} {
		if err := p.Revoke(ctx, id); err != nil {
			t.Fatalf("Revoke(%q): %v", id, err)
		}
	}
	if err := p.Accept(ctx, nil); err != nil {
		t.Fatalf("Accept(nil): %v", err)
	}
}

// Demand (with one job queued): the first event carries demand, and the
// job shows up in it.
func Demand(t T, p ci.Pool) {
	t.Helper()
	rec := &recorder{want: func(ev ci.Event) bool { return ev.Demand >= 1 }}
	rec.run(t, p)
	if first := rec.events[0]; first.Demand < 0 {
		t.Fatalf("first event has no demand: %+v", first)
	}
	if !rec.ok {
		t.Fatalf("a queued job never showed as demand: %+v", rec.events)
	}
}

// RunStops: Run returns once its context ends (nil or the context's error).
func RunStops(t T, p ci.Pool) {
	t.Helper()
	rec := &recorder{want: func(ci.Event) bool { return true }}
	rec.run(t, p)
}

// recorder collects events until one satisfies want (or a timeout).
type recorder struct {
	mu     sync.Mutex
	want   func(ci.Event) bool
	events []ci.Event
	ok     bool
	cancel context.CancelFunc
}

func (r *recorder) HandleEvent(_ context.Context, ev ci.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	if r.want(ev) {
		r.ok = true
		r.cancel()
	}
	return nil
}

// Timeout bounds each Run the checks make.
var Timeout = 10 * time.Second

// run runs p until want or Timeout; Run must deliver events and return no
// error but its context's.
func (r *recorder) run(t T, p ci.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	r.cancel = cancel
	err := p.Run(ctx, r)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run: %v", err)
	}
	if len(r.events) == 0 {
		t.Fatalf("Run delivered no event")
	}
}
