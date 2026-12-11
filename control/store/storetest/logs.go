package storetest

import (
	"testing"

	"github.com/bigbadbyte/runbox/control/store"
)

// LogsContract runs the run-log suite; open returns new, empty logs per
// subtest in which runs "r1" and "r2" exist (a Store creates them; other
// logs know no runs).
func LogsContract(t *testing.T, open func(t *testing.T) store.Logs) {
	for name, f := range logChecks {
		t.Run(name, func(t *testing.T) { f(t, open(t)) })
	}
}

// logChecks are the run-log contract's clauses.
var logChecks = map[string]func(T, store.Logs){
	"log append":    logAppend,
	"log reads":     logReads,
	"log runs":      logRuns,
	"log isolation": logIsolation,
	"log many":      logMany,
}

func logAppend(t T, l store.Logs) {
	if evs, err := l.Events(ctx, "r1", 0, 0); err != nil || len(evs) != 0 {
		t.Fatal(evs, err)
	}
	last, err := l.AppendEvents(ctx, "r1", store.Event{At: t0, Job: "a", Type: "log", Data: []byte(`"1"`)}, store.Event{Type: "log"})
	if err != nil || last != 2 {
		t.Fatal(last, err)
	}
	if last, _ = l.AppendEvents(ctx, "r1", store.Event{Seq: 77, Type: "state"}); last != 3 {
		t.Fatal(last)
	}
	if last, err = l.AppendEvents(ctx, "r1"); err != nil || last != 3 {
		t.Fatal("append nothing:", last, err)
	}
	logKept(t, l)
}

// logKept: what logAppend stored reads back.
func logKept(t T, l store.Logs) {
	evs, _ := l.Events(ctx, "r1", 0, 0)
	if len(evs) != 3 || !evs[0].At.Equal(t0) || evs[0].Job != "a" || evs[2].Seq != 3 || evs[2].Type != "state" {
		t.Fatal(evs)
	}
}

func logReads(t T, l store.Logs) {
	_, err := l.AppendEvents(ctx, "r1", store.Event{Job: "a", Type: "log", Data: []byte(`"1"`)}, store.Event{}, store.Event{})
	check(t, err)
	if evs, err := l.Events(ctx, "r1", 1, 1); err != nil || len(evs) != 1 || evs[0].Seq != 2 {
		t.Fatal(evs, err)
	}
	if evs, _ := l.Events(ctx, "r1", -5, 0); len(evs) != 3 || evs[0].Seq != 1 || string(evs[0].Data) != `"1"` || evs[2].Seq != 3 {
		t.Fatal(evs)
	}
	if evs, _ := l.Events(ctx, "r1", 3, 0); len(evs) != 0 {
		t.Fatal(evs)
	}
}

// Each run has its own sequence.
func logRuns(t T, l store.Logs) {
	_, _ = l.AppendEvents(ctx, "r1", store.Event{Type: "a"}, store.Event{Type: "b"})
	last, err := l.AppendEvents(ctx, "r2", store.Event{Type: "c"})
	if err != nil || last != 1 {
		t.Fatal(last, err)
	}
	if evs, _ := l.Events(ctx, "r2", 0, 0); len(evs) != 1 || evs[0].Type != "c" {
		t.Fatal(evs)
	}
}

// Changing what was handed in or read out doesn't change the log.
func logIsolation(t T, l store.Logs) {
	data := []byte("x")
	_, _ = l.AppendEvents(ctx, "r1", store.Event{Data: data})
	data[0] = 'y'
	evs, _ := l.Events(ctx, "r1", 0, 0)
	if len(evs) != 1 || string(evs[0].Data) != "x" {
		t.Fatal(evs)
	}
	evs[0].Data[0] = 'z'
	if again, _ := l.Events(ctx, "r1", 0, 0); string(again[0].Data) != "x" {
		t.Fatal(again)
	}
}

// A long log reads back whole and in pages (file logs split it in chunks).
func logMany(t T, l store.Logs) {
	const n = 2500
	for i := 0; i < n; i += 100 {
		evs := make([]store.Event, 100)
		for j := range evs {
			evs[j] = store.Event{Type: "log", Data: []byte(`1`)}
		}
		if _, err := l.AppendEvents(ctx, "r1", evs...); err != nil {
			t.Fatal(err)
		}
	}
	all, err := l.Events(ctx, "r1", 0, 0)
	if err != nil || len(all) != n || all[n-1].Seq != n {
		t.Fatal(len(all), err)
	}
	page, _ := l.Events(ctx, "r1", 999, 1002)
	if len(page) != 1002 || page[0].Seq != 1000 || page[1001].Seq != 2001 {
		t.Fatal(len(page), page[0].Seq)
	}
}

// WithRuns creates runs "r1" and "r2" in s, for LogsContract on a Store.
func WithRuns(t *testing.T, s store.Store) store.Store {
	t.Helper()
	for _, id := range []string{"r1", "r2"} {
		if err := s.CreateRun(ctx, run(id, "ci", store.Queued, t0)); err != nil {
			t.Fatal(err)
		}
	}
	return s
}
