// Package notifytest is the contract every notify.Notifier passes: call
// Contract from the implementation's tests.
package notifytest

import (
	"context"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/notify"
)

// T is what the checks need of a *testing.T.
type T interface {
	Helper()
	Fatal(args ...any)
}

// Received reads what the far end got (nil: nothing yet).
type Received func() []notify.Message

// Open returns a notifier whose far end accepts (refuse false) or refuses
// every message, and a way to read what it received.
type Open func(t *testing.T, refuse bool) (notify.Notifier, Received)

// Contract runs the suite.
func Contract(t *testing.T, open Open) {
	t.Run("delivers", func(t *testing.T) { n, got := open(t, false); Delivers(t, n, got) })
	t.Run("refused", func(t *testing.T) { n, _ := open(t, true); Refused(t, n) })
}

// Sample is the message the checks send.
var Sample = notify.Message{Event: "run.ended", ID: "r1", Workflow: "ci", Version: "v1", State: "failed",
	Created: time.Unix(100, 0).UTC(), Finished: time.Unix(160, 0).UTC(), Trigger: "push", RerunOf: "r0",
	Jobs: []notify.Job{{Name: "build", State: "failed"}}}

// Delivers: the far end gets the message, whole.
func Delivers(t T, n notify.Notifier, got Received) {
	t.Helper()
	if err := n.Notify(context.Background(), Sample); err != nil {
		t.Fatal(err)
	}
	all := got()
	if len(all) != 1 || !same(all[0], Sample) {
		t.Fatal(all)
	}
}

// Refused: a far end that refuses makes Notify fail.
func Refused(t T, n notify.Notifier) {
	t.Helper()
	if err := n.Notify(context.Background(), Sample); err == nil {
		t.Fatal("refused notification reported sent")
	}
}

func same(a, b notify.Message) bool {
	if len(a.Jobs) != len(b.Jobs) {
		return false
	}
	for i := range a.Jobs {
		if a.Jobs[i] != b.Jobs[i] {
			return false
		}
	}
	a.Jobs, b.Jobs = nil, nil
	return a.Created.Equal(b.Created) && a.Finished.Equal(b.Finished) &&
		a.Event == b.Event && a.ID == b.ID && a.Workflow == b.Workflow && a.Version == b.Version &&
		a.State == b.State && a.Trigger == b.Trigger && a.RerunOf == b.RerunOf
}
