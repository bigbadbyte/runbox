package store_test

import (
	"errors"
	"testing"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/store/storetest"
)

func TestMemory(t *testing.T) {
	storetest.Contract(t, func(*testing.T) store.Store { return store.NewMemory() })
	storetest.WorkflowsContract(t, func(*testing.T) store.Workflows { return store.NewMemory() })
	storetest.LogsContract(t, func(t *testing.T) store.Logs { return storetest.WithRuns(t, store.NewMemory()) })
}

func TestStates(t *testing.T) {
	for _, c := range []struct {
		from, to store.State
		ok       bool
	}{
		{store.Queued, store.Assigned, true},
		{store.Assigned, store.Queued, true},
		{store.Running, store.TimedOut, true},
		{store.Queued, store.Succeeded, false},
		{store.Queued, store.Skipped, true},
		{store.Skipped, store.Queued, false},
		{store.Succeeded, store.Running, false},
	} {
		if err := store.Move(c.from, c.to); (err == nil) != c.ok || (err != nil && !errors.Is(err, store.ErrTransition)) {
			t.Errorf("%s → %s: %v", c.from, c.to, err)
		}
	}
	for s, final := range map[store.State]bool{store.Queued: false, store.Running: false, store.Failed: true, store.Cancelled: true} {
		if s.Final() != final {
			t.Errorf("%s final=%v", s, s.Final())
		}
	}
}
