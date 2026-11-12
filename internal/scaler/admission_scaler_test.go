package scaler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/testutil"
)

func admScaler(t *testing.T, rt *testutil.Fake, profile string, max int, l *Ledger, need Capacity, prio int) *Scaler {
	t.Helper()
	s := New(Options{Profile: profile, ScaleSetName: "ci", MaxRunners: max, NamePrefix: "gha-" + profile + "-",
		MaxLifetime: time.Hour, IdleTimeout: time.Hour, Ledger: l, Need: need, Priority: prio}, &fakePool{}, rt)
	t.Cleanup(func() { s.Shutdown(context.Background(), true) })
	return s
}

// Two 12-CPU-min profiles on 16 CPUs (the RFC's live check, in-process):
// the second waits until the first one's runner is gone.
func TestAdmissionSecondHeavyWaits(t *testing.T) {
	rt := testutil.NewFake()
	l := NewLedger(Capacity{CPUs: 16, MemoryMB: 1 << 20}, nil)
	a := admScaler(t, rt, "a", 1, l, Capacity{CPUs: 12}, 0)
	b := admScaler(t, rt, "b", 1, l, Capacity{CPUs: 12}, 0)
	ctx := context.Background()
	_ = a.HandleEvent(ctx, ev(stats(1)))
	_ = b.HandleEvent(ctx, ev(stats(1)))
	if a.Count() != 1 || b.Count() != 0 {
		t.Fatalf("want a=1 b=0 (b has no room), got a=%d b=%d", a.Count(), b.Count())
	}
	if l.Booked().CPUs != 12 || l.Waiting("b/ci").IsZero() {
		t.Fatalf("booked=%v, b waiting=%v", l.Booked(), l.Waiting("b/ci"))
	}
	// a's runner finishes and is removed: its booking is released, b starts
	rt.Exit(idOf(t, rt, "a/ci"))
	waitFor(t, func() bool { return a.Count() == 0 && l.Booked().CPUs < 12 }) // booking released just after the list drops it
	_ = a.HandleEvent(ctx, ev(stats(0)))
	if err := b.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if b.Count() != 1 || l.Booked().CPUs != 12 {
		t.Fatalf("b should have started on a's freed room: b=%d booked=%v", b.Count(), l.Booked())
	}
	if !l.Waiting("b/ci").IsZero() {
		t.Error("b still listed as waiting")
	}
}

// Normal runners keep starting while nothing waits, and none are gated
// without a min (prod config: no min = no admission).
func TestAdmissionNoMinUnchanged(t *testing.T) {
	rt := testutil.NewFake()
	l := NewLedger(Capacity{CPUs: 1, MemoryMB: 1}, nil)
	s := admScaler(t, rt, "default", 4, l, Capacity{}, 0)
	_ = s.HandleEvent(context.Background(), ev(stats(4)))
	if s.Count() != 4 || !l.Booked().zero() {
		t.Fatalf("runners without min must start as before: count=%d booked=%v", s.Count(), l.Booked())
	}
}

func TestAdmissionReleasedOnStartFailureAndAdoptionBooks(t *testing.T) {
	rt := testutil.NewFake()
	rt.StartErr = errors.New("boom")
	l := NewLedger(Capacity{CPUs: 8, MemoryMB: 1 << 20}, nil)
	s := admScaler(t, rt, "p", 2, l, Capacity{CPUs: 4}, 0)
	_ = s.HandleEvent(context.Background(), ev(stats(1)))
	if !l.Booked().zero() {
		t.Fatalf("booking leaked on failed start: %v", l.Booked())
	}
	rt.StartErr = nil
	// adoption after a restart books at the profile's current min
	rt.Add("p/ci", runtime.Container{Handle: testutil.FakeHandle("old"), Name: "gha-p-old", Running: true, Created: time.Now()})
	s2 := admScaler(t, rt, "p", 2, l, Capacity{CPUs: 4}, 0)
	if err := s2.Adopt(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l.Booked().CPUs != 4 {
		t.Fatalf("adopted runner not booked: %v", l.Booked())
	}
}

// A runner whose removal fails keeps its booking (like its budget slot)
// until the container is confirmed gone.
func TestAdmissionBookedUntilConfirmedRemoval(t *testing.T) {
	rt := &flakyRT{Fake: testutil.NewFake(), fail: true}
	l := NewLedger(Capacity{CPUs: 8, MemoryMB: 1 << 20}, nil)
	clk := &clock{t: time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)}
	s := New(Options{Profile: "p", ScaleSetName: "ci", MaxRunners: 1, NamePrefix: "gha-p-",
		MaxLifetime: time.Hour, IdleTimeout: 10 * time.Hour, RemoveRetry: time.Minute, Now: clk.Now,
		Ledger: l, Need: Capacity{CPUs: 6}}, &fakePool{}, rt)
	t.Cleanup(func() { rt.setFail(false); s.Shutdown(context.Background(), true) })
	ctx := context.Background()
	_ = s.HandleEvent(ctx, ev(stats(1)))
	clk.Add(2 * time.Hour) // retire -> remove fails
	_ = s.Tick(ctx)
	if rt.Count() != 1 || l.Booked().CPUs != 6 {
		t.Fatalf("booking dropped before the container is gone: containers=%d booked=%v", rt.Count(), l.Booked())
	}
	rt.setFail(false)
	clk.Add(2 * time.Minute)
	_ = s.HandleEvent(ctx, ev(stats(0)))
	_ = s.Tick(ctx)
	if rt.Count() != 0 || !l.Booked().zero() {
		t.Fatalf("booking kept after removal: containers=%d booked=%v", rt.Count(), l.Booked())
	}
}

// A profile that stops while waiting must not block the others.
func TestAdmissionShutdownWithdrawsClaim(t *testing.T) {
	rt := testutil.NewFake()
	l := NewLedger(Capacity{CPUs: 16, MemoryMB: 1 << 20}, nil)
	a := admScaler(t, rt, "a", 1, l, Capacity{CPUs: 12}, 0)
	heavy := admScaler(t, rt, "heavy", 1, l, Capacity{CPUs: 12}, 9)
	small := admScaler(t, rt, "small", 2, l, Capacity{CPUs: 4}, 0)
	ctx := context.Background()
	_ = a.HandleEvent(ctx, ev(stats(1))) // 12 of 16
	_ = heavy.HandleEvent(ctx, ev(stats(1)))
	// heavy waits for a. small's 1st runner may use the 4 heavy doesn't
	// need (heavy still gets 16-4 once a is gone); a 2nd would leave 8
	_ = small.HandleEvent(ctx, ev(stats(2)))
	if small.Count() != 1 {
		t.Fatalf("small: want 1 runner (the 2nd yields to heavy), have %d", small.Count())
	}
	rt.Exit(idOf(t, rt, "a/ci")) // a's runner finishes: 8 free
	booked := func() float64 { return l.Booked().CPUs }
	before := booked()
	waitFor(t, func() bool { return a.Count() == 0 && booked() < before })
	_ = a.HandleEvent(ctx, ev(stats(0)))
	if err := small.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if small.Count() != 1 {
		t.Fatalf("while heavy waits, small must not take its room: %d", small.Count())
	}
	heavy.Shutdown(ctx, true) // stops waiting
	if err := small.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if small.Count() != 2 {
		t.Fatalf("heavy stopped: small must get the room, has %d", small.Count())
	}
}

// idOf returns the running container of owner (profile/ci). Fake.IDs()
// is a map, so IDs()[0] would pick any profile's runner (flaky).
func idOf(t *testing.T, rt *testutil.Fake, owner string) string {
	t.Helper()
	cs, _ := rt.List(context.Background(), owner)
	if len(cs) == 0 {
		t.Fatalf("no container of %s", owner)
	}
	return cs[0].ID
}
