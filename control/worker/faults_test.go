package worker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/exec"
)

var errDisk = errors.New("disk on fire")

// flaky is a store whose named call fails once armed.
type flaky struct {
	store.Store
	mu    sync.Mutex
	armed string
	after int // calls of that kind to let through first
}

func (s *flaky) trip(call string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.armed != call {
		return false
	}
	if s.after > 0 {
		s.after--
		return false
	}
	return true
}

func (s *flaky) AppendEvents(ctx context.Context, run string, evs ...store.Event) (int64, error) {
	if s.trip("append") {
		return 0, errDisk
	}
	return s.Store.AppendEvents(ctx, run, evs...)
}

func (s *flaky) UpdateRun(ctx context.Context, id string, fn func(*store.Run) error) (store.Run, error) {
	if s.trip("update") {
		return store.Run{}, errDisk
	}
	return s.Store.UpdateRun(ctx, id, fn)
}

func TestStoreFaults(t *testing.T) {
	for _, c := range []struct {
		call  string
		after int
	}{
		{"update", 0}, // start
		{"append", 0}, // start's state event
		{"append", 1}, // an agent event: the run fails, fail's own event fails too
		{"append", 2}, // the same, fail's event stored
		{"update", 1}, // progress: recorded as the run's error
		{"update", 7}, // finish (after start and 6 progress updates)
		{"append", 9}, // finish's state event
	} {
		f := newFixture(t, ok)
		fl := &flaky{Store: f.st}
		f.w.Ledger = ledger.Local{Store: fl, Queue: f.q}
		f.submit(t, "r1", wf)
		fl.armed, fl.after = c.call, c.after
		if _, err := f.w.Once(bg); !errors.Is(err, errDisk) {
			t.Errorf("%s after %d: %v", c.call, c.after, err)
		}
	}
}

// fail itself can't store the failure.
func TestFailFaults(t *testing.T) {
	f := newFixture(t, ok)
	fl := &flaky{Store: f.st}
	f.w.Ledger, f.w.Dir = ledger.Local{Store: fl, Queue: f.q}, "/nonexistent/dir"
	f.submit(t, "r1", wf)
	fl.armed, fl.after = "update", 1
	if _, err := f.w.Once(bg); !errors.Is(err, errDisk) {
		t.Fatal(err)
	}
	// A run no longer running (cancelled meanwhile) is left as it is.
	f = newFixture(t, ok)
	f.submit(t, "r1", wf)
	_, _ = f.st.UpdateRun(bg, "r1", func(r *store.Run) error { r.State = store.Cancelled; return nil })
	l, _ := f.q.Lease("w1", nil)
	if err := f.w.fail(bg, l, errDisk); !errors.Is(err, errDisk) {
		t.Fatal(err)
	}
	if r, _ := f.st.GetRun(bg, "r1"); r.State != store.Cancelled {
		t.Fatal(r.State)
	}
}

// badQueue fails Complete with an unexpected error.
type badQueue struct{ Queue }

func (badQueue) Complete(context.Context, sched.Lease) error { return errDisk }

func TestCompleteFault(t *testing.T) {
	f := newFixture(t, ok)
	f.w.Queue = badQueue{f.w.Queue}
	f.submit(t, "r1", wf)
	if _, err := f.w.Once(bg); !errors.Is(err, errDisk) {
		t.Fatal(err)
	}
	f = newFixture(t, ok)
	f.w.Queue, f.w.Dir = badQueue{f.w.Queue}, "/nonexistent/dir"
	f.submit(t, "r1", wf)
	if _, err := f.w.Once(bg); !errors.Is(err, errDisk) || strings.Contains(err.Error(), "nonexistent") {
		t.Fatal(err)
	}
}

func TestDefaults(t *testing.T) {
	w := &Worker{}
	if time.Since(w.now()) > time.Minute || orDefault(0, time.Second) != time.Second || orDefault(2, time.Second) != 2 {
		t.Fatal("defaults")
	}
	fixed := time.Unix(5, 0)
	w.Now = func() time.Time { return fixed }
	if !w.now().Equal(fixed) || orEmpty(nil) == nil {
		t.Fatal("now / orEmpty")
	}
}

// downQueue can't be reached (a remote control plane that is away).
type downQueue struct {
	Queue
	beats int
	mu    sync.Mutex
}

func (q *downQueue) Lease(context.Context, string, []string) (sched.Lease, bool, error) {
	return sched.Lease{}, false, errDisk
}

func (q *downQueue) Heartbeat(context.Context, sched.Lease) (sched.Lease, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.beats++
	return sched.Lease{}, errDisk
}

func TestQueueDown(t *testing.T) {
	f := newFixture(t, ok)
	f.w.Queue = &downQueue{}
	if ran, err := f.w.Once(bg); ran || !errors.Is(err, errDisk) {
		t.Fatal(ran, err)
	}
	// Heartbeats that fail while the lease is still valid don't lose it;
	// once it has run out, they do.
	for _, c := range []struct {
		ttl  time.Duration
		lost bool
	}{{time.Hour, false}, {-time.Second, true}} {
		f = newFixture(t, func(ctx context.Context, _ exec.Instance) exec.Outcome {
			select {
			case <-ctx.Done():
				return exec.Outcome{Result: exec.Cancelled}
			case <-time.After(30 * time.Millisecond):
				return exec.Outcome{Result: exec.Success}
			}
		})
		f.submit(t, "r1", wf)
		l, _ := f.q.Lease("w1", nil)
		l.Expires = time.Now().Add(c.ttl)
		dq := &downQueue{Queue: f.w.Queue}
		f.w.Queue = dq
		err := f.w.handle(bg, l)
		if lost := err != nil && strings.Contains(err.Error(), "lease lost"); lost != c.lost || (!c.lost && err != nil) {
			t.Errorf("ttl %v: %v", c.ttl, err)
		}
		dq.mu.Lock()
		if dq.beats == 0 {
			t.Errorf("ttl %v: no heartbeat", c.ttl)
		}
		dq.mu.Unlock()
	}
}
