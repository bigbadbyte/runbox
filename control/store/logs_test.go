package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/store/storetest"
)

// WithLogs: events go to the logs, only for runs the store has; the
// registry stays when the store keeps one.
func TestWithLogs(t *testing.T) {
	storetest.Contract(t, func(*testing.T) store.Store { return store.WithLogs(store.NewMemory(), anyRun{store.NewMemory()}) })
	logs := storetest.WithRuns(t, store.NewMemory())
	s := store.WithLogs(store.NewMemory(), logs)
	ctx := context.Background()
	if _, err := s.AppendEvents(ctx, "r1", store.Event{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.Events(ctx, "r1", 0, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	_ = s.CreateRun(ctx, store.Run{ID: "r1"})
	_, _ = s.AppendEvents(ctx, "r1", store.Event{Type: "x"})
	if evs, _ := logs.Events(ctx, "r1", 0, 0); len(evs) != 1 || evs[0].Type != "x" {
		t.Fatal(evs)
	}
	if _, ok := s.(store.Workflows); !ok {
		t.Fatal("registry lost")
	}
	if _, ok := store.WithLogs(struct{ store.Store }{store.NewMemory()}, logs).(store.Workflows); ok {
		t.Fatal("registry made up")
	}
}

// anyRun is a Memory log that makes up each run it is asked about.
type anyRun struct{ *store.Memory }

func (a anyRun) AppendEvents(ctx context.Context, run string, evs ...store.Event) (int64, error) {
	_ = a.CreateRun(ctx, store.Run{ID: run})
	return a.Memory.AppendEvents(ctx, run, evs...)
}

func (a anyRun) Events(ctx context.Context, run string, after int64, limit int) ([]store.Event, error) {
	_ = a.CreateRun(ctx, store.Run{ID: run})
	return a.Memory.Events(ctx, run, after, limit)
}

// OnEnd tells of each run that ends, once, after it is stored.
func TestOnEnd(t *testing.T) {
	var ended []string
	s := store.OnEnd(store.NewMemory(), func(r store.Run) { ended = append(ended, r.ID+":"+string(r.State)) })
	storetest.Contract(t, func(*testing.T) store.Store { return store.OnEnd(store.NewMemory(), func(store.Run) {}) })
	ctx := context.Background()
	_ = s.CreateRun(ctx, store.Run{ID: "r1", State: store.Running})
	set := func(st store.State) func(*store.Run) error {
		return func(r *store.Run) error { r.State = st; return nil }
	}
	_, _ = s.UpdateRun(ctx, "r1", set(store.Running))
	_, _ = s.UpdateRun(ctx, "r1", set(store.Failed))
	_, _ = s.UpdateRun(ctx, "r1", set(store.Failed))
	_, _ = s.UpdateRun(ctx, "zz", set(store.Failed))
	_ = s.CreateRun(ctx, store.Run{ID: "r2", State: store.Queued})
	_, _ = s.UpdateRun(ctx, "r2", func(r *store.Run) error { r.State = store.Cancelled; return errors.New("no") })
	if len(ended) != 1 || ended[0] != "r1:failed" {
		t.Fatal(ended)
	}
	if _, ok := s.(store.Workflows); !ok {
		t.Fatal("registry lost")
	}
}
