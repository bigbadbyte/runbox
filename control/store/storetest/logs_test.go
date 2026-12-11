package storetest

import (
	"context"
	"testing"

	"github.com/bigbadbyte/runbox/control/store"
)

func TestLogsContractOnMemory(t *testing.T) {
	LogsContract(t, func(t *testing.T) store.Logs { return WithRuns(t, store.NewMemory()) })
}

// brokenLogs is a Memory log with one fault switched on.
type brokenLogs struct {
	store.Store
	fault string
	alias *[]byte
}

func (b brokenLogs) AppendEvents(ctx context.Context, run string, evs ...store.Event) (int64, error) {
	switch {
	case b.fault == "append":
		return 0, errBroken
	case b.fault == "one-seq" && run == "r2":
		_, _ = b.Store.AppendEvents(ctx, "r1", evs...)
		return b.Store.AppendEvents(ctx, "r1")
	case b.fault == "alias" && len(evs) == 1:
		*b.alias = evs[0].Data
	case b.fault == "drop-big" && len(evs) == 100:
		return b.Store.AppendEvents(ctx, run, evs[:99]...)
	}
	n, err := b.Store.AppendEvents(ctx, run, evs...)
	if b.fault == "seq" {
		return n + 1, err
	}
	return n, err
}

func (b brokenLogs) Events(ctx context.Context, run string, after int64, limit int) ([]store.Event, error) {
	evs, err := b.Store.Events(ctx, run, after, limit)
	switch {
	case b.fault == "events":
		return nil, errBroken
	case b.fault == "alias" && len(evs) == 1:
		evs[0].Data = *b.alias
	case b.fault == "short-page" && limit > 1 && len(evs) > 1:
		evs = evs[:len(evs)-1]
	case b.fault == "negative" && after < 0:
		return nil, nil
	}
	return evs, err
}

func logsFail(t *testing.T, f func(T, store.Logs), fault string) bool {
	r := &recorder{}
	l := brokenLogs{Store: WithRuns(t, store.NewMemory()), fault: fault, alias: new([]byte)}
	done := make(chan struct{})
	go func() { defer close(done); f(r, l) }()
	<-done
	return r.failed
}

// Every clause catches the faults it is about.
func TestLogClausesCatchFaults(t *testing.T) {
	for clause, faults := range map[string][]string{
		"log append":    {"append", "seq", "events"},
		"log reads":     {"append", "events", "negative"},
		"log runs":      {"one-seq"},
		"log isolation": {"alias"},
		"log many":      {"append", "drop-big", "short-page", "events"},
	} {
		for _, f := range faults {
			if !logsFail(t, logChecks[clause], f) {
				t.Errorf("%s: fault %q not caught", clause, f)
			}
		}
		if logsFail(t, logChecks[clause], "") {
			t.Errorf("%s: fails on good logs", clause)
		}
	}
}
