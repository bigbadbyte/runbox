package ledger

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

var bg = context.Background()

type clock struct{}

func (clock) Now() time.Time { return time.Now() }

var errDisk = errors.New("disk on fire")

// failing fails AppendEvents or UpdateRun.
type failing struct {
	store.Store
	call string
}

func (s failing) AppendEvents(ctx context.Context, run string, evs ...store.Event) (int64, error) {
	if s.call == "append" {
		return 0, errDisk
	}
	return s.Store.AppendEvents(ctx, run, evs...)
}

func (s failing) UpdateRun(ctx context.Context, id string, fn func(*store.Run) error) (store.Run, error) {
	if s.call == "update" {
		return store.Run{}, errDisk
	}
	return s.Store.UpdateRun(ctx, id, fn)
}

func setup(t *testing.T) (Local, sched.Lease) {
	t.Helper()
	l := Local{Store: store.NewMemory(), Queue: sched.New(clock{}, time.Minute), Now: time.Now}
	run := store.Run{ID: "r1", State: store.Queued, Jobs: []store.Job{{Name: "build", State: store.Queued, Steps: 1},
		{Name: "test", State: store.Queued, Steps: 1}, {Name: "docs", State: store.Queued, Steps: 1}}}
	if err := l.Store.CreateRun(bg, run); err != nil {
		t.Fatal(err)
	}
	_, _ = l.Queue.Enqueue(sched.Item{ID: "r1", Labels: []string{"x"}})
	if _, ok, _ := l.Lease(bg, sched.Offer{Worker: "w"}); ok {
		t.Fatal("leased without the label")
	}
	lease, ok, err := l.Lease(bg, sched.Offer{Worker: "w", Labels: []string{"x"}})
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	return l, lease
}

func events(t *testing.T, l Local) []string {
	t.Helper()
	evs, _ := l.Store.Events(bg, "r1", 0, 0)
	var out []string
	for _, e := range evs {
		out = append(out, e.Job+":"+e.Type+":"+string(e.Data))
	}
	return out
}

func TestLifecycle(t *testing.T) {
	l, lease := setup(t)
	if _, err := l.Start(bg, lease); err != nil {
		t.Fatal(err)
	}
	err := l.Record(bg, lease, Record{Job: "build (1, a)", Type: stepStart}, Record{Job: "build (1, b)", Type: stepStart},
		Record{Job: "build (1, a)", Type: "log", Data: []byte(`{}`)}, Record{Job: "build (1, a)", Type: stepEnd},
		Record{Job: "build (1, b)", Type: stepEnd}, Record{Job: "build (1, a)", Type: stepEnd, Data: []byte(`{"phase":"post"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Record(bg, lease, Record{Job: "test", Type: "log", Data: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	r, _ := l.Store.GetRun(bg, "r1")
	if r.State != store.Running || r.Jobs[0].State != store.Running || r.Jobs[0].Done != 1 || r.Jobs[0].Started.IsZero() {
		t.Fatalf("%+v", r)
	}
	finish(t, l, lease)
}

func finish(t *testing.T, l Local, lease sched.Lease) {
	t.Helper()
	lease, err := l.Heartbeat(bg, lease)
	if err != nil {
		t.Fatal(err)
	}
	end := End{State: store.Failed, Jobs: map[string]store.State{"build": store.Failed, "test": store.Skipped}}
	if err := l.Finish(bg, lease, end); err != nil {
		t.Fatal(err)
	}
	r, _ := l.Store.GetRun(bg, "r1")
	if r.State != store.Failed || r.Jobs[0].State != store.Failed || r.Jobs[1].State != store.Skipped ||
		r.Jobs[2].State != store.Cancelled || r.Finished.IsZero() {
		t.Fatalf("%+v", r)
	}
	checkEnd(t, l, lease)
}

func checkEnd(t *testing.T, l Local, lease sched.Lease) {
	t.Helper()
	if st, err := l.State(bg, lease); st != store.Failed || err != nil {
		t.Fatal(st, err)
	}
	evs := events(t, l)
	if len(evs) != 9 || evs[0] != `:state:{"state":"running"}` || evs[8] != `:state:{"state":"failed"}` {
		t.Fatal(evs)
	}
	if err := l.Complete(bg, lease); err != nil {
		t.Fatal(err)
	}
}

// Without the current lease nothing is written (fencing).
func TestFencing(t *testing.T) {
	l, lease := setup(t)
	old := lease
	old.Attempt = 0
	if _, err := l.Start(bg, old); !errors.Is(err, sched.ErrStale) {
		t.Fatal(err)
	}
	if err := l.Record(bg, old, Record{Type: "log"}); !errors.Is(err, sched.ErrStale) {
		t.Fatal(err)
	}
	if err := l.Finish(bg, old, End{State: store.Succeeded}); !errors.Is(err, sched.ErrStale) {
		t.Fatal(err)
	}
	if err := l.Finish(bg, lease, End{State: store.Running}); !errors.Is(err, store.ErrTransition) {
		t.Fatal(err)
	}
	if evs := events(t, l); len(evs) != 0 {
		t.Fatal(evs)
	}
}

// A run cancelled through the API: its worker may log its last lines; its
// end is not stored over the cancel.
func TestCancelled(t *testing.T) {
	l, lease := setup(t)
	if _, err := l.Start(bg, lease); err != nil {
		t.Fatal(err)
	}
	_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error { r.State = store.Cancelled; return nil })
	_ = l.Queue.Cancel("r1")
	if err := l.Record(bg, lease, Record{Job: "build", Type: "log"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Finish(bg, lease, End{State: store.Succeeded}); err != nil {
		t.Fatal(err)
	}
	if r, _ := l.Store.GetRun(bg, "r1"); r.State != store.Cancelled {
		t.Fatal(r.State)
	}
	if _, err := l.Start(bg, lease); !errors.Is(err, sched.ErrStale) {
		t.Fatal(err)
	}
}

// A run cancelled in the store but still leased: Start refuses it, Finish
// leaves it.
func TestEndedInStore(t *testing.T) {
	l, lease := setup(t)
	_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error { r.State = store.Cancelled; return nil })
	if _, err := l.Start(bg, lease); !errors.Is(err, store.ErrTransition) {
		t.Fatal(err)
	}
	if err := l.Finish(bg, lease, End{State: store.Succeeded}); err != nil {
		t.Fatal(err)
	}
}

// A run already running (its earlier lease was lost) starts over; its
// jobs keep their environment and refusal.
func TestRestart(t *testing.T) {
	l, lease := setup(t)
	_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error {
		r.State, r.Jobs[0].State, r.Jobs[0].Done = store.Running, store.Succeeded, 1
		r.Jobs[0].Environment, r.Jobs[0].Refused = "prod", "no"
		return nil
	})
	run, err := l.Start(bg, lease)
	if err != nil || run.Jobs[0].State != store.Queued || run.Jobs[0].Done != 0 || run.Jobs[0].Steps != 1 ||
		run.Jobs[0].Environment != "prod" || run.Jobs[0].Refused != "no" {
		t.Fatalf("%+v %v", run, err)
	}
}

func TestStoreFaults(t *testing.T) {
	for _, call := range []string{"append", "update"} {
		l, lease := setup(t)
		f := Local{Store: failing{l.Store, call}, Queue: l.Queue}
		if _, err := f.Start(bg, lease); !errors.Is(err, errDisk) {
			t.Errorf("start %s: %v", call, err)
		}
		if err := f.Record(bg, lease, Record{Type: stepEnd}); !errors.Is(err, errDisk) {
			t.Errorf("record %s: %v", call, err)
		}
		_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error { r.State = store.Running; return nil })
		if err := f.Finish(bg, lease, End{State: store.Succeeded}); !errors.Is(err, errDisk) {
			t.Errorf("finish %s: %v", call, err)
		}
	}
}

func TestHelpers(t *testing.T) {
	for _, c := range []struct {
		from, to store.State
		ok       bool
	}{
		{store.Queued, store.Succeeded, true},
		{store.Queued, store.Skipped, true},
		{store.Assigned, store.Failed, true},
		{store.Succeeded, store.Failed, false},
		{store.Assigned, store.Assigned, false},
	} {
		if err := Reach(c.from, c.to); (err == nil) != c.ok {
			t.Errorf("%s → %s: %v", c.from, c.to, err)
		}
	}
	if JobOf("build (1.24, linux)") != "build" || JobOf("a") != "a" || jobEnd(store.Queued, "") != store.Cancelled {
		t.Fatal("JobOf / jobEnd")
	}
	if time.Since((Local{}).now()) > time.Minute || !strings.Contains(sched.ErrStale.Error(), "lease") {
		t.Fatal("now")
	}
}

// An action's pre/post step events don't count as the job's steps.
func TestHookEvents(t *testing.T) {
	if !hook([]byte(`{"phase":"post"}`)) || hook([]byte(`{}`)) || hook(nil) {
		t.Fatal("hook")
	}
	run := &store.Run{Jobs: []store.Job{{Name: "b", State: store.Running, Steps: 2}}}
	progress(run, Record{Job: "b", Type: stepEnd, Data: []byte(`{"phase":"pre"}`)}, time.Now())
	progress(run, Record{Job: "b", Type: stepEnd, Data: []byte(`{}`)}, time.Now())
	if run.Jobs[0].Done != 1 {
		t.Fatal(run.Jobs[0].Done)
	}
}
