package scaler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// resets counts ResetKept calls; err fails them.
type resets struct {
	mu  sync.Mutex
	n   int
	err error
}

func (r *resets) reset(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	return r.err
}

func (r *resets) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}

// The kept state is dropped after a failed create (not after an admission
// refusal), and after a job timeout; a completed job keeps it.
func TestResetKept(t *testing.T) {
	rs := &resets{}
	f := newFixture(t, func(o *Options, _ *hub.Config) {
		o.ResetKept, o.JobTimeout, o.MaxRunners = rs.reset, 10*time.Minute, 1
	})
	f.sc.SetOnline(true)
	f.backend.CreateErr = errors.New("no runtime")
	f.event(ci.Event{Demand: 1})
	if rs.count() != 1 {
		t.Fatalf("after failed create: %d", rs.count())
	}
	f.backend.CreateErr = nil
	f.event(ci.Event{Demand: 1})
	n := f.names()
	f.event(ci.Event{Demand: 1, Completed: []ci.RunnerJob{{Runner: n[0]}}})
	if rs.count() != 1 {
		t.Fatalf("after completed job: %d", rs.count())
	}
	n = f.names()
	f.event(ci.Event{Demand: 0, Started: []ci.RunnerJob{{Runner: n[0]}}})
	rs.err = errors.New("image in use")
	f.clock.Add(11 * time.Minute)
	f.sc.Tick(bg)
	if rs.count() != 2 || len(f.names()) != 0 {
		t.Fatalf("after job timeout: %d %v", rs.count(), f.names())
	}
}

func TestResetKeptNotOnAdmission(t *testing.T) {
	rs := &resets{}
	f := newFixture(t, func(o *Options, c *hub.Config) {
		o.ResetKept = rs.reset
		c.Admission = &hub.Ledger{CPUs: 1}
		p := c.Profiles["gha"]
		p.Resources = hub.Resources{CPUs: 2}
		c.Profiles["gha"] = p
	})
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	if rs.count() != 0 {
		t.Fatalf("reset on an admission refusal: %d", rs.count())
	}
}

// deadlineHub records whether Delete got a deadline.
type deadlineHub struct {
	*hub.Hub
	left time.Duration
}

func (h *deadlineHub) Delete(ctx context.Context, c string, hd hub.Handle) error {
	if d, ok := ctx.Deadline(); ok {
		h.left = time.Until(d)
	}
	return h.Hub.Delete(ctx, c, hd)
}

func TestRemoveTimeout(t *testing.T) {
	f := newFixture(t, nil)
	dh := &deadlineHub{Hub: f.hub}
	o := f.opts
	o.RemoveTimeout = time.Hour
	sc, err := New(o, f.pool, dh)
	if err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	if err := sc.HandleEvent(bg, ci.Event{Demand: 1}); err != nil {
		t.Fatal(err)
	}
	for n := range sc.Runners() {
		_ = sc.HandleEvent(bg, ci.Event{Completed: []ci.RunnerJob{{Runner: n}}})
	}
	if dh.left < 59*time.Minute || dh.left > time.Hour {
		t.Fatalf("deadline %v", dh.left)
	}
}
