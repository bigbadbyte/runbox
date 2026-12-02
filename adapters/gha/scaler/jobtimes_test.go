package scaler

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// fullRec records every optional part too.
type fullRec struct {
	rec
	runs   []Run
	phases map[string]time.Duration
	total  time.Duration
	times  []time.Duration // startup, queued pairs
	waits  []time.Duration
	pmu    sync.Mutex
}

func (r *fullRec) JobsAcquired(n int) { r.inc("acquired:" + strconv.Itoa(n)) }
func (r *fullRec) JobTimes(startup, queued time.Duration, run Run) {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	r.times = append(r.times, startup, queued)
	r.runs = append(r.runs, run)
}
func (r *fullRec) JobCompletedRun(res string, d time.Duration, run Run) {
	r.JobCompleted(res, d)
	r.pmu.Lock()
	r.runs = append(r.runs, run)
	r.pmu.Unlock()
}
func (r *fullRec) Prep(p map[string]time.Duration, total time.Duration, _ Run) {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	r.phases, r.total = p, total
	r.inc("prep")
}
func (r *fullRec) AdmissionDeferred(res string) { r.inc("deferred:" + res) }
func (r *fullRec) CapDeferred()                 { r.inc("capDeferred") }
func (r *fullRec) AdmissionWait(d time.Duration) {
	r.pmu.Lock()
	r.waits = append(r.waits, d)
	r.pmu.Unlock()
}

func ftoa(t time.Time) string { return strconv.FormatFloat(float64(t.UnixNano())/1e9, 'f', 6, 64) }

// Acquired jobs, startup/queue times with the job's run, the completed
// job's run, and the prep timeline read from the image's phases file.
func TestJobTimesAndPrep(t *testing.T) {
	r := &fullRec{}
	f := newFixture(t, func(o *Options, _ *hub.Config) {
		o.Recorder, o.PrepReadDelay = r, 2*time.Second
		o.ImageVersion = func(context.Context, string) string { return "0.21.1" }
	})
	f.sc.SetOnline(true)
	j := runJob("j1", "7", "ci")
	j.QueuedAt, j.AssignedAt = f.clock.Now().Add(-10*time.Second), f.clock.Now().Add(-4*time.Second)
	j.PoolAssignedAt = f.clock.Now().Add(-9 * time.Second)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1", Job: j}}})
	n := f.names()[0]
	if r.get("acquired:1") != 1 || f.sc.Stats().Images[0] != (RunnerImage{Ref: "runner:1", Version: "0.21.1"}) {
		t.Fatalf("acquired %v images %+v", r.counts, f.sc.Stats().Images)
	}
	now := time.Now()
	f.phases(n, "entrypoint "+ftoa(now)+"\ndockerd_start "+ftoa(now.Add(100*time.Millisecond))+"\ndockerd_ready "+
		ftoa(now.Add(2*time.Second))+"\nrunner_start "+ftoa(now.Add(2100*time.Millisecond))+"\njob_hook "+ftoa(now.Add(3*time.Second))+
		"\njob_ready "+ftoa(now.Add(3100*time.Millisecond))+"\n")
	f.clock.Add(30 * time.Second)
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n, Job: j}}})
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n, Job: j}}}) // again: once
	f.sc.WaitAttach()
	r.pmu.Lock()
	if len(r.times) != 2 || r.times[0] != 30*time.Second || r.times[1] != 6*time.Second || r.runs[0] != (Run{WorkflowRunID: "7", Runner: n, Event: j.Event}) {
		t.Errorf("times %v runs %+v", r.times, r.runs)
	}
	if r.phases["dockerd"] < time.Second || r.phases["register"] != 0 || r.get("prep") != 1 {
		t.Errorf("prep %v %d", r.phases, r.get("prep"))
	}
	r.pmu.Unlock()
	f.clock.Add(time.Minute)
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n, Result: "success", Job: j}}})
	if r.get("job:success") != 1 || r.durs[0] != time.Minute || r.runs[len(r.runs)-1].WorkflowRunID != "7" {
		t.Fatalf("completed %v %v %+v", r.counts, r.durs, r.runs)
	}
}

// The prep reader gives up when the runner is gone, or the scaler shuts
// down, and reports after the delay without job_ready; nothing without a
// file reader.
func TestPrepReaderEnds(t *testing.T) {
	r := &fullRec{}
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.Recorder, o.PrepReadDelay = r, 200*time.Millisecond })
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	n := f.names()
	f.event(ci.Event{Demand: 2, Started: []ci.RunnerJob{{Runner: n[0]}}})
	f.sc.WaitAttach()
	if r.get("prep") != 1 {
		t.Fatalf("no report after the delay: %v", r.counts)
	}
	f.sc.mu.Lock()
	rn := f.sc.runners[n[1]]
	f.sc.mu.Unlock()
	if f.sc.readPhases(bg, "gone", rn.handle, &Phases{}, time.Now().Add(time.Hour)) {
		t.Fatal("gone runner read")
	}
	f.sc.quitOnce.Do(func() { close(f.sc.quit) })
	if f.sc.readPhases(bg, n[1], rn.handle, &Phases{}, time.Now().Add(time.Hour)) {
		t.Fatal("read after shutdown")
	}
	noFiles := &runner{name: "x"}
	(&Scaler{o: Options{Now: time.Now}}).notePrepLocked(bg, noFiles, ci.RunnerJob{})
	if noFiles.phases.JobStarted.IsZero() {
		t.Fatal("job start not marked")
	}
}

// A plain Recorder still gets JobCompleted; the optional parts are no-ops.
func TestPlainRecorder(t *testing.T) {
	r := &rec{}
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.Recorder = r })
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1"}}})
	n := f.names()[0]
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n}}})
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n, Result: "failure"}}})
	f.sc.WaitAttach()
	if r.get("job:failure") != 1 {
		t.Fatalf("%v", r.counts)
	}
	f.sc.arec().CapDeferred()
	f.sc.arec().AdmissionDeferred("cpus")
	f.sc.arec().AdmissionWait(0)
	jr, ok := f.sc.jrec()
	jr.JobCompletedRun("", 0, Run{})
	jr.Prep(nil, 0, Run{})
	if ok {
		t.Fatal("plain recorder has no JobRecorder")
	}
}

// Refusal causes count per resource and set the queue reason; a cap
// refusal counts as a cap deferral and is no wait for room; the wait's
// length is recorded when it ends.
func TestAdmissionCausesAndQueue(t *testing.T) {
	r := &fullRec{}
	f := newFixture(t, func(o *Options, c *hub.Config) {
		o.Recorder = r
		c.Admission = &hub.Ledger{CPUs: 1}
		p := c.Profiles["gha"]
		p.Resources = hub.Resources{CPUs: 1}
		c.Profiles["gha"] = p
	})
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 3})
	if st := f.sc.Stats(); r.get("deferred:cpus") != 1 || st.Queue != 2 || st.QueueReason != "cpus" {
		t.Fatalf("deferred %v stats %+v", r.counts, st)
	}
	f.clock.Add(time.Minute)
	f.event(ci.Event{Demand: 1, Completed: []ci.RunnerJob{{Runner: f.names()[0]}}})
	waitFor(t, "replacement", func() bool { f.sc.Tick(bg); return len(f.names()) == 1 && f.sc.wait.since.IsZero() })
	r.pmu.Lock()
	if len(r.waits) == 0 || r.waits[0] < time.Minute {
		t.Errorf("waits %v", r.waits)
	}
	r.pmu.Unlock()
	if st := f.sc.Stats(); st.Queue != 0 || st.QueueReason != "" {
		t.Fatalf("queue after the target: %+v", st)
	}
	f.sc.mu.Lock()
	f.sc.deferAdmission(&hub.Refusal{Causes: []string{QueueSlots}})
	f.sc.mu.Unlock()
	if r.get("capDeferred") != 1 || !f.sc.wait.since.IsZero() {
		t.Fatalf("cap: %v wait %v", r.counts, f.sc.wait.since)
	}
}

func TestQueueReasons(t *testing.T) {
	for _, c := range []struct {
		causes []string
		want   string
	}{{nil, "slots"}, {[]string{"memAvailable"}, "memAvailable"}, {[]string{"reserved"}, "reserved"}, {[]string{"bogus"}, "slots"}} {
		if got := queueReason(c.causes); got != c.want {
			t.Errorf("%v: %s, want %s", c.causes, got, c.want)
		}
	}
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.MaxRunners = 1 })
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 4})
	if st := f.sc.Stats(); st.Queue != 3 || st.QueueReason != QueueSlots {
		t.Fatalf("beyond maxRunners: %+v", st)
	}
	f.sc.mu.Lock()
	f.sc.deferAdmission(errors.New("not admission"))
	f.sc.mu.Unlock()
	if strings.Join(QueueReasons, ",") != "slots,cpus,memory,disk,memAvailable,reserved,space" {
		t.Fatal(QueueReasons)
	}
}
