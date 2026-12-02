package scaler

import (
	"errors"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/hub"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
)

type overdueRec struct{ rec }

func (r *overdueRec) AdmissionOverdue() { r.inc("overdue") }

// A wait for room past runner.timeouts.admission warns and counts once; the
// runner keeps waiting (nothing evicted). A start that gets room ends the
// wait, so the next one counts again.
func TestAdmissionOverdue(t *testing.T) {
	r := &overdueRec{}
	f := newFixture(t, func(o *Options, c *hub.Config) {
		o.Recorder, o.AdmissionTimeout = r, time.Minute
		c.Admission = &hub.Ledger{CPUs: 1}
		p := c.Profiles["gha"]
		p.Resources = hub.Resources{CPUs: 1}
		c.Profiles["gha"] = p
	})
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	if len(f.names()) != 1 || r.get("overdue") != 0 {
		t.Fatalf("runners %v overdue %d", f.names(), r.get("overdue"))
	}
	f.clock.Add(30 * time.Second)
	f.sc.Tick(bg)
	if r.get("overdue") != 0 {
		t.Fatal("overdue before the timeout")
	}
	f.clock.Add(31 * time.Second)
	f.sc.Tick(bg)
	f.clock.Add(time.Minute)
	f.sc.Tick(bg)
	if r.get("overdue") != 1 {
		t.Fatalf("overdue %d, want once per wait", r.get("overdue"))
	}
	// room frees: the waiting runner starts, the wait ends
	f.event(ci.Event{Demand: 1, Completed: []ci.RunnerJob{{Runner: f.names()[0]}}})
	waitFor(t, "second runner", func() bool { f.sc.Tick(bg); return len(f.names()) == 1 && f.sc.wait.since.IsZero() })
}

// Off (0) never counts; a recorder without the optional part is fine; a
// non-admission error is no wait.
func TestAdmissionOverdueOff(t *testing.T) {
	f := newFixture(t, nil)
	f.sc.deferAdmission(errors.New("create failed"))
	if !f.sc.wait.since.IsZero() {
		t.Fatal("non-admission error started a wait")
	}
	f.sc.deferAdmission(&hub.Refusal{Reason: "cpus"})
	f.clock.Add(time.Hour)
	f.sc.deferAdmission(hub.ErrAdmission)
	if f.sc.wait.overdue {
		t.Fatal("timeout 0 reported")
	}
	if err := f.sc.Update(Live{MaxRunners: 3, AdmissionTimeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	f.sc.deferAdmission(hub.ErrAdmission) // nopRecorder: logs only
	if !f.sc.wait.overdue {
		t.Fatal("not reported")
	}
}
