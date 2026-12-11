// Package storetest is the contract every store.Store passes (Memory,
// sqlite): call Contract from the implementation's tests.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

// T is what the checks need of a *testing.T (a recorder in this
// package's own tests).
type T interface {
	Helper()
	Fatal(args ...any)
	Errorf(format string, args ...any)
}

// Contract runs the suite; open returns a new, empty store per subtest.
func Contract(t *testing.T, open func(t *testing.T) store.Store) {
	for name, f := range checks {
		t.Run(name, func(t *testing.T) { f(t, open(t)) })
	}
}

// checks are the contract's clauses.
var checks = map[string]func(T, store.Store){
	"create and get": createGet,
	"list":           list,
	"update":         update,
	"events":         events,
	"event reads":    eventReads,
	"isolation":      isolation,
}

var (
	ctx = context.Background()
	t0  = time.Unix(1000, 0).UTC()
)

func run(id, wf string, s store.State, at time.Time) store.Run {
	return store.Run{ID: id, Workflow: wf, State: s, Created: at, Inputs: map[string]any{"n": 1.0}, Source: []byte("on: push"),
		Priority: 2, Group: "g-" + wf, CancelInProgress: true, Labels: []string{"linux", "x64"}, RerunOf: "r0",
		Event: "push", Untrusted: true, Payload: []byte(`{"ref":"main"}`), Needs: sched.Resources{CPUs: 1.5, MemoryMB: 512, DiskMB: 9},
		Jobs: []store.Job{{Name: "build", State: s, Steps: 3, Environment: "prod", Refused: "no"}}}
}

func check(t T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func createGet(t T, s store.Store) {
	check(t, s.CreateRun(ctx, run("r1", "ci", store.Queued, t0)))
	if err := s.CreateRun(ctx, run("r1", "ci", store.Queued, t0)); !errors.Is(err, store.ErrExists) {
		t.Fatal(err)
	}
	r, err := s.GetRun(ctx, "r1")
	if err != nil || !asCreated(r) {
		t.Fatal(r, err)
	}
	if _, err := s.GetRun(ctx, "zz"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}

// asCreated: r is run("r1", "ci", …) as stored.
func asCreated(r store.Run) bool {
	queue := r.Priority == 2 && r.Group == "g-ci" && r.CancelInProgress && len(r.Labels) == 2 && r.Labels[1] == "x64" && r.RerunOf == "r0"
	return queue && triggered(r) && r.Workflow == "ci" && jobAsCreated(r.Jobs[0]) && r.Inputs["n"] == 1.0 && r.Created.Equal(t0) &&
		string(r.Source) == "on: push"
}

func jobAsCreated(j store.Job) bool {
	return j.Steps == 3 && j.Environment == "prod" && j.Refused == "no"
}

func triggered(r store.Run) bool {
	return r.Event == "push" && r.Untrusted && string(r.Payload) == `{"ref":"main"}` && r.Needs == sched.Resources{CPUs: 1.5, MemoryMB: 512, DiskMB: 9}
}

func list(t T, s store.Store) {
	for i, wf := range []string{"ci", "deploy", "ci", "ci"} {
		st := store.Queued
		switch i {
		case 2:
			st = store.Succeeded
		case 3:
			st = store.Waiting
		}
		check(t, s.CreateRun(ctx, run(fmt.Sprint("r", i), wf, st, t0.Add(time.Duration(i)*time.Second))))
	}
	check(t, s.CreateRun(ctx, run("r9", "same", store.Queued, t0)))
	check(t, s.CreateRun(ctx, run("r8", "same", store.Queued, t0)))
	ids := func(f store.Filter) string {
		rs, err := s.ListRuns(ctx, f)
		check(t, err)
		var out []string
		for _, r := range rs {
			out = append(out, r.ID)
		}
		return fmt.Sprint(out)
	}
	for f, want := range map[store.Filter]string{
		{Workflow: "ci", Limit: 9}:            "[r3 r2 r0]",
		{Workflow: "ci"}:                      "[r3 r2 r0]",
		{Workflow: "ci", State: store.Queued}: "[r0]",
		{State: store.Waiting}:                "[r3]",
		{Workflow: "ci", Limit: 2}:            "[r3 r2]",
		{Workflow: "none"}:                    "[]",
		{Workflow: "same"}:                    "[r9 r8]",
	} {
		if got := ids(f); got != want {
			t.Errorf("%+v: %s, want %s", f, got, want)
		}
	}
}

func update(t T, s store.Store) {
	check(t, s.CreateRun(ctx, run("r1", "ci", store.Queued, t0)))
	r, err := s.UpdateRun(ctx, "r1", func(r *store.Run) error {
		r.ID = "hijack"
		r.Jobs[0].Done = 2
		err := store.Move(r.State, store.Assigned)
		r.State = store.Assigned
		return err
	})
	if err != nil || r.ID != "r1" || r.Jobs[0].Done != 2 {
		t.Fatal(r, err)
	}
	_, err = s.UpdateRun(ctx, "r1", func(r *store.Run) error {
		r.Jobs[0].Done = 99
		return store.Move(r.State, store.Succeeded)
	})
	if !errors.Is(err, store.ErrTransition) {
		t.Fatal(err)
	}
	if got, _ := s.GetRun(ctx, "r1"); got.Jobs[0].Done != 2 || got.State != store.Assigned {
		t.Fatal("aborted update was kept:", got)
	}
	if _, err := s.UpdateRun(ctx, "zz", func(*store.Run) error { return nil }); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}

func events(t T, s store.Store) {
	check(t, s.CreateRun(ctx, run("r1", "ci", store.Queued, t0)))
	if evs, err := s.Events(ctx, "r1", 0, 0); err != nil || len(evs) != 0 {
		t.Fatal(evs, err)
	}
	last, err := s.AppendEvents(ctx, "r1", store.Event{Job: "a", Type: "log", Data: []byte(`"1"`)}, store.Event{Type: "log"})
	if err != nil || last != 2 {
		t.Fatal(last, err)
	}
	last, _ = s.AppendEvents(ctx, "r1", store.Event{Seq: 77, Type: "state"})
	if last != 3 {
		t.Fatal(last)
	}
	if _, err := s.AppendEvents(ctx, "zz"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}

func eventReads(t T, s store.Store) {
	check(t, s.CreateRun(ctx, run("r1", "ci", store.Queued, t0)))
	_, err := s.AppendEvents(ctx, "r1", store.Event{Job: "a", Type: "log", Data: []byte(`"1"`)}, store.Event{}, store.Event{})
	check(t, err)
	evs, err := s.Events(ctx, "r1", 1, 1)
	if err != nil || len(evs) != 1 || evs[0].Seq != 2 {
		t.Fatal(evs, err)
	}
	if evs, _ := s.Events(ctx, "r1", -5, 0); len(evs) != 3 || evs[0].Seq != 1 || string(evs[0].Data) != `"1"` || evs[2].Seq != 3 {
		t.Fatal(evs)
	}
	if evs, _ := s.Events(ctx, "r1", 3, 0); len(evs) != 0 {
		t.Fatal(evs)
	}
	if _, err := s.Events(ctx, "zz", 0, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}

// Changing what a store returned, or what was handed to it, doesn't change
// the stored state.
func isolation(t T, s store.Store) {
	r := run("r1", "ci", store.Queued, t0)
	check(t, s.CreateRun(ctx, r))
	r.Jobs[0].Name, r.Inputs["n"], r.Source[0], r.Payload[0] = "changed", 2.0, 'X', 'X'
	got, _ := s.GetRun(ctx, "r1")
	got.Jobs[0].Name = "changed"
	data := []byte("x")
	_, _ = s.AppendEvents(ctx, "r1", store.Event{Data: data})
	data[0] = 'y'
	again, _ := s.GetRun(ctx, "r1")
	evs, _ := s.Events(ctx, "r1", 0, 0)
	if again.Jobs[0].Name != "build" || again.Inputs["n"] != 1.0 || string(evs[0].Data) != "x" || again.Source[0] != 'o' || again.Payload[0] != '{' {
		t.Fatal(again, evs)
	}
}
