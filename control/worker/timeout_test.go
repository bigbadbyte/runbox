package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/exec"
)

// block runs until its context ends, as a real runner stopping its sandbox.
func block(ctx context.Context, _ exec.Instance) exec.Outcome {
	<-ctx.Done()
	return exec.Outcome{Result: exec.Cancelled}
}

// lastEvent is the data of the run's last event (its final state event).
func lastEvent(t *testing.T, f *fixture) string {
	t.Helper()
	evs, _ := f.st.Events(bg, "r1", 0, 0)
	return string(evs[len(evs)-1].Data)
}

// A job past its timeout-minutes is stopped and ends timed-out; so does a
// run whose only failures are timeouts.
func TestJobTimeout(t *testing.T) {
	f := newFixture(t, block)
	f.submit(t, "r1", strings.Replace(wf, "build: {runs-on: x,", "build: {runs-on: x, timeout-minutes: 0.001,", 1))
	if _, err := f.w.Once(bg); err != nil {
		t.Fatal(err)
	}
	r, _ := f.st.GetRun(bg, "r1")
	if r.State != store.TimedOut || jobStates(r) != "timed-out skipped skipped" {
		t.Fatalf("%+v", r)
	}
	if ev := lastEvent(t, f); !strings.Contains(ev, "timeout-minutes: build") {
		t.Fatal(ev)
	}
}

// A timeout and a plain failure: the job that timed out says so, the run
// failed.
func TestJobTimeoutAndFailure(t *testing.T) {
	src := `on: workflow_dispatch
jobs:
  slow: {runs-on: x, timeout-minutes: 0.001, steps: [{run: a}]}
  bad: {runs-on: x, steps: [{run: b}]}
`
	f := newFixture(t, func(ctx context.Context, in exec.Instance) exec.Outcome {
		if in.Job.ID == "bad" {
			return exec.Outcome{Result: exec.Failure, Err: errors.New("create sandbox: no backend")}
		}
		return block(ctx, in)
	})
	f.submit(t, "r1", src)
	_, _ = f.st.UpdateRun(bg, "r1", func(r *store.Run) error {
		r.Jobs = []store.Job{{Name: "slow", State: store.Queued, Steps: 1}, {Name: "bad", State: store.Queued, Steps: 1}}
		return nil
	})
	if _, err := f.w.Once(bg); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.st.GetRun(bg, "r1"); r.State != store.Failed || jobStates(r) != "timed-out failed" {
		t.Fatalf("%+v", r)
	}
	// the runner's error reaches the run's log
	if ev := lastEvent(t, f); !strings.Contains(ev, "timeout-minutes: slow; bad: create sandbox: no backend") {
		t.Fatal(ev)
	}
}

// A run past the worker's RunTimeout is stopped and ends timed-out.
func TestRunTimeout(t *testing.T) {
	f := newFixture(t, block)
	f.w.RunTimeout = 50 * time.Millisecond
	f.submit(t, "r1", wf)
	start := time.Now()
	if _, err := f.w.Once(bg); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatal("not stopped:", d)
	}
	r, _ := f.st.GetRun(bg, "r1")
	if r.State != store.TimedOut || r.Jobs[0].State.Final() == false {
		t.Fatalf("%+v", r)
	}
	if ev := lastEvent(t, f); !strings.Contains(ev, "run timeout 50ms") {
		t.Fatal(ev)
	}
}
